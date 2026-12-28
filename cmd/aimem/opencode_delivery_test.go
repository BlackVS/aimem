package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestOpenCodePluginPutsInAHubDeliveryBehindALine (return 1 of #504, B1):
// the plugin's context hook puts in a text whose delivery stands behind
// the local channel's line, and the prompt hook and the waiter keep
// isDelivery's meaning. The suite has no TypeScript runtime, so the test
// holds both predicates and their callers in the source.
func TestOpenCodePluginPutsInAHubDeliveryBehindALine(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", ".opencode", "plugin", "aimem.ts"))
	if err != nil {
		t.Fatal(err)
	}
	src := strings.ReplaceAll(string(b), "\r\n", "\n")
	for _, want := range []string{
		`const HUB_DELIVERY_OPENING = "aimem: messages from other agents through the hub."`,
		"function isDelivery(text: string): boolean {\n  return [DELIVERY_OPENING, HUB_DELIVERY_OPENING].some((o) => text === o || text.startsWith(o + \"\\n\"))\n}",
		"function carriesDelivery(text: string): boolean {\n  return isDelivery(text) || [DELIVERY_OPENING, HUB_DELIVERY_OPENING].some((o) => text.includes(\"\\n\\n\" + o + \"\\n\") || text.endsWith(\"\\n\\n\" + o))\n}",
		// the context hook
		"if (a.text && (a.start || carriesDelivery(a.text))) {\n          await putIn(sid, a.text)",
		// the prompt hook's reclaim and the waiter's arm
		"if (!a.start && a.text && !isDelivery(a.text)) {",
		"if (a.ok && claimed.has(sid) && (!a.text || isDelivery(a.text) || point === \"prompt\")) arm(sid)",
	} {
		if !strings.Contains(src, want) {
			t.Errorf("the plugin no longer has:\n%s", want)
		}
	}
	if n := strings.Count(src, "carriesDelivery("); n != 2 {
		t.Errorf("carriesDelivery is used %d times, want its definition and the context hook only", n-1)
	}
	if n := strings.Count(src, "isDelivery("); n != 4 {
		t.Errorf("isDelivery appears %d times, want its definition, carriesDelivery, reclaim and arm", n)
	}
}
