package msgstore

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// hubTextCalls are the hub store's calls for names claimed by claimHub,
// each fetch under a new key.
func hubTextCalls(s *Store, handles map[string]string) textCalls {
	fetch := 0
	return textCalls{
		send: func(from string, req SendRequest) (Message, error) {
			return s.HubSend(from, "hs-"+from, handles[from], hubOwner, req)
		},
		find: func(name string, req FindRequest) (Thread, error) {
			return s.HubFind(name, "hs-"+name, handles[name], hubOwner, req)
		},
		deliver: func(name string, req DeliverRequest) (Delivery, error) {
			fetch++
			return s.HubDeliver(name, "hs-"+name, handles[name], hubOwner, req, fmt.Sprintf("fetch-%d", fetch))
		},
		foreign: "local",
	}
}

// claimHub registers each name for hubOwner with hubKey and claims it for
// the session "hs-NAME", and returns each claim's handle.
func claimHub(t *testing.T, s *Store, names ...string) map[string]string {
	t.Helper()
	handles := map[string]string{}
	for _, n := range names {
		keyedHub(t, s, n)
		c, err := s.HubClaim(n, hubKey, "hs-"+n, false, hubOwner)
		if err != nil {
			t.Fatal(err)
		}
		handles[n] = c.Handle
	}
	return handles
}

// hubSpelling is each text of the local store as the hub's store says it
// (comment 905, rows T1 to T13): the registry, the service that knows it,
// who releases and admits, the delivery's opening and its sender. The
// foreign registry a scenario's refusals quote is the other one.
var hubSpelling = spelling{strings.NewReplacer(
	`"hub:`, `"local:`,
	`registry "hub"`, `registry "local"`,
	"local:", "hub:",
	`this machine's local service knows only "local"`, `this hub knows only "hub"`,
	"the operator releases it with `aimem conversations release", "the hub's administrator releases it with `aimem conversations hub release",
	"until the operator releases it with `aimem conversations release", "until the hub's administrator releases it with `aimem conversations hub release",
	"the operator adds a name with `aimem conversations add`", "the hub's administrator adds a name with `aimem conversations hub add`",
	DeliveryOpening, HubDeliveryOpening,
	"delivered by aimem's local service.", "delivered by the hub.",
	" "+CriticalRule, "", // the hub takes no critical message
)}

// spelling is the replacer, then the hub's release command, which names
// the hold by its number (the external review's return 1 on #500).
type spelling struct{ r *strings.Replacer }

var hubReleaseCommand = regexp.MustCompile("`aimem conversations hub release (hub:c[0-9]+)`")

func (p spelling) Replace(s string) string {
	return hubReleaseCommand.ReplaceAllString(p.r.Replace(s), "`aimem conversations hub release $1 --hold N`, N from `aimem conversations hub held`")
}

// TestHubTextsSpeakForTheHub runs the local golden's scenario on a hub
// store, through the hub's calls with each session's handle. Every text is
// the local one in the hub's spelling, and once the addresses the scenario
// itself sends from the other registry are taken out, nothing names the
// local service, this machine or a local command.
func TestHubTextsSpeakForTheHub(t *testing.T) {
	s, _ := openHub(t)
	s.unbounded = true // as open does for the local store; the scenario sets the bounds for its hold
	handles := claimHub(t, s, "a", "b", "c", "d")
	got := textScenario(s, hubTextCalls(s, handles))
	raw, err := os.ReadFile(filepath.Join("testdata", "local-texts.golden"))
	if err != nil {
		t.Fatal(err)
	}
	want := hubSpelling.Replace(strings.ReplaceAll(string(raw), "\r\n", "\n"))
	gotSteps, wantSteps := strings.Split(got, "\n== "), strings.Split(want, "\n== ")
	var gotShort, wantShort []string // every address a delivery gave as a line or counted
	if len(gotSteps) != len(wantSteps) {
		t.Fatalf("%d steps, want %d", len(gotSteps), len(wantSteps))
	}
	for i := range gotSteps {
		g, gHeads := budgetFree(gotSteps[i])
		w, wHeads := budgetFree(wantSteps[i])
		step := strings.SplitN(wantSteps[i], "\n", 2)[0]
		if len(gHeads) != len(wHeads) {
			t.Fatalf("step %q: %d deliveries, want %d", step, len(gHeads), len(wHeads))
		}
		for k := range gHeads {
			gs, ws := sameWholeTexts(t, step, gHeads[k], wHeads[k])
			gotShort, wantShort = append(gotShort, gs...), append(wantShort, ws...)
		}
		if g == w {
			continue
		}
		gl, wl := strings.Split(g, "\n"), strings.Split(w, "\n")
		for j := 0; j < len(gl) && j < len(wl); j++ {
			if gl[j] != wl[j] {
				t.Fatalf("step %q differs from the local text in the hub's spelling:\n got %q\nwant %q", step, gl[j], wl[j])
			}
		}
		t.Fatalf("step %q: %d lines, want %d", step, len(gl), len(wl))
	}
	if g, w := distinct(gotShort), distinct(wantShort); g != w {
		t.Fatalf("the hub's deliveries gave lines or counts to\n%s\nthe local ones to\n%s", g, w)
	}
	// The hub's calls that the local scenario has no step for (the
	// disposition of the first external return of pull request 499): a
	// name spelled like a conversation, registered and claimed, and a send
	// to "all" or "all:team" without a conversation.
	var extra []string
	note := func(err error) {
		if err == nil {
			t.Fatal("a hub call that must be refused was not")
		}
		extra = append(extra, err.Error())
	}
	note(CheckHubRegister("c12", "codex", "r"))
	_, err = s.HubRegister("c12", "codex", "r", hubOwner.UserID, hubAdmin)
	note(err)
	_, err = s.HubClaim("c12", hubKey, "hs-x", false, hubOwner)
	note(err)
	for _, to := range []string{"all", "all:team", "all@owner"} {
		_, err = s.HubSend("a", "hs-a", handles["a"], hubOwner, SendRequest{To: []string{to}, Subject: "s", Text: "t", IdempotencyKey: "wide-" + to})
		note(err)
	}
	for _, e := range extra[:3] {
		if !strings.Contains(e, "(hub:c12)") {
			t.Fatalf("a name spelled like a conversation: %q", e)
		}
	}
	for _, e := range extra[3:] {
		if e != hubWideAll {
			t.Fatalf("a wide all on the hub: %q", e)
		}
	}
	scan := got + "\n" + strings.Join(extra, "\n")
	for _, sent := range []string{`"local:c1#1"`, `"local:c1"`, `"local:a"`, `"local:b"`, `registry "local"`} {
		scan = strings.ReplaceAll(scan, sent, "")
	}
	for _, bad := range []string{"local", "local:", "local service", "this machine", "on this machine", "aimem conversations add", "aimem conversations release", "aimem names claim", "aimem names enable", "aimem names reissue-key", "the operator"} {
		if i := strings.Index(scan, bad); i >= 0 {
			t.Fatalf("a hub text holds %q: %q", bad, scan[max(0, i-80):min(len(scan), i+80)])
		}
	}
	for _, need := range []string{"hub:a", "hub:c1#1", HubDeliveryOpening, "`aimem conversations hub release hub:c2 --hold N`, N from `aimem conversations hub held`", "`aimem conversations hub add`", `this hub knows only "hub" conversations`, `this hub knows only "hub" names`, "(hub:c12)"} {
		if !strings.Contains(got, need) {
			t.Fatalf("no hub text holds %q", need)
		}
	}
}

// budgetFree takes out of a step what depends on how much fits in
// DeliveryLimit: a delivery's notice lines, its count line and the blank
// lines between its parts, and the
// lists of its header line, which it returns. A hub address is two
// characters shorter than a local one, so a full delivery on the hub puts
// one line more in before it counts the rest; what each text says is
// compared in full, and which messages a delivery put in is compared as a
// set (sameMessagesPutIn).
func budgetFree(step string) (string, []string) {
	var keep, heads []string
	for _, line := range strings.Split(step, "\n") {
		switch {
		case strings.HasPrefix(line, "delivery refuse "):
			heads = append(heads, line)
			keep = append(keep, "delivery")
		case line == "":
		case strings.HasSuffix(line, "; read it with find by its address.") && strings.Contains(line, " from "):
		case strings.Contains(line, " more messages wait for ") && strings.HasSuffix(line, "reads one by its address."):
		default:
			keep = append(keep, line)
		}
	}
	return strings.Join(keep, "\n"), heads
}

// sameWholeTexts checks that two delivery header lines put in the same
// messages whole and repeated the same, and returns the addresses each gave
// as a line or counted.
func sameWholeTexts(t *testing.T, step, got, want string) ([]string, []string) {
	t.Helper()
	f := func(head, label string) []string {
		i := strings.Index(head, label+" [")
		if i < 0 {
			t.Fatalf("step %q: no %s in %q", step, label, head)
		}
		return strings.Fields(strings.SplitN(head[i+len(label)+2:], "]", 2)[0])
	}
	for _, label := range []string{"read", "repeated"} {
		if g, w := strings.Join(f(got, label), " "), strings.Join(f(want, label), " "); g != w {
			t.Fatalf("step %q: the hub's delivery %s %s, the local one %s", step, label, g, w)
		}
	}
	if strings.SplitN(got, ",", 2)[0] != strings.SplitN(want, ",", 2)[0] {
		t.Fatalf("step %q: %s, want %s", step, got, want)
	}
	return append(f(got, "noticed"), f(got, "counted")...), append(f(want, "noticed"), f(want, "counted")...)
}

// distinct is a list's distinct entries, sorted, on one line.
func distinct(list []string) string {
	seen := map[string]bool{}
	var out []string
	for _, a := range list {
		if !seen[a] {
			seen[a] = true
			out = append(out, a)
		}
	}
	sort.Strings(out)
	return strings.Join(out, " ")
}

// TestFullSizeCountsTheRegistry: the size of a message's status line counts
// its registry's spelling (comment 905, T13), "hub:" on the hub.
func TestFullSizeCountsTheRegistry(t *testing.T) {
	m := Message{Address: "local:c1#1", Recipients: []Recipient{{Name: "a", Status: "read"}, {Name: "b", Status: "accepted"}}}
	local := fullSize(m)
	m.Address = "hub:c1#1"
	if hub := fullSize(m); local-hub != 2*(len("local")-len("hub")) {
		t.Fatalf("local %d, hub %d", local, hub)
	}
}

// TestWideAllFollowsTheRegistry: the local refusal of a wider "all" stays
// byte for byte, and the hub's names the hub.
func TestWideAllFollowsTheRegistry(t *testing.T) {
	for _, to := range []string{"all", "all:team", "all@owner"} {
		r := SendRequest{To: []string{to}, Subject: "s", Text: "t", IdempotencyKey: "k"}
		if err := r.validate(LocalReg); err == nil || err.Error() != wideAll {
			t.Fatalf("local %s: %v", to, err)
		}
		if err := r.validate(HubReg); err == nil || err.Error() != hubWideAll {
			t.Fatalf("hub %s: %v", to, err)
		}
	}
	if !strings.Contains(wideAll, "in a local conversation") || strings.Contains(hubWideAll, "local") {
		t.Fatal("the texts changed places")
	}
}
