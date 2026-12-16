package server

// The OpenAPI parity test (DESIGN-hub-sync): the embedded spec and the
// route table must describe the same surface with the same auth
// contract, in both directions, or CI fails — a spec that drifts is a
// slow lie, and this project has already paid for docs that drifted.

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"aimem/internal/access"
)

func TestOpenAPIMatchesRouteTable(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct {
			XRole    string `json:"x-role"`
			Security *[]any `json:"security"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatalf("embedded spec is not valid JSON: %v", err)
	}
	s, _ := testServer(t)
	public := map[string]bool{}
	for path := range s.publicGETs() {
		public[path] = true
	}
	seen := map[string]string{} // "METHOD path" -> expected role
	for _, rt := range s.Routes() {
		path := rt.Pattern
		if path == "/{$}" {
			path = "/"
		}
		want := "writer"
		switch {
		case rt.Admin:
			want = "admin"
		case public[path]:
			want = "public"
		case rt.Method+" "+rt.Pattern == enrollRedeemPattern:
			// No bearer is evaluated: the enrollment subcode in the body
			// is the authority (enrollment.v1 §3).
			want = "subcode"
		}
		key := strings.ToLower(rt.Method) + " " + path
		seen[key] = want

		ops, ok := spec.Paths[path]
		if !ok {
			t.Errorf("route %s %s missing from openapi.json", rt.Method, path)
			continue
		}
		op, ok := ops[strings.ToLower(rt.Method)]
		if !ok {
			t.Errorf("method %s missing from openapi.json path %s", rt.Method, path)
			continue
		}
		if op.XRole != want {
			t.Errorf("%s %s: spec says x-role %q, route table says %q",
				rt.Method, path, op.XRole, want)
		}
		// A route the bearer gate does not authenticate must override the
		// spec's root bearer requirement, or schema consumers send one.
		if (want == "public" || want == "subcode") && (op.Security == nil || len(*op.Security) != 0) {
			t.Errorf("%s %s: x-role %q needs \"security\": [] to override the root bearer requirement", rt.Method, path, want)
		}
	}
	// Reverse: nothing in the spec that the server does not serve.
	for path, ops := range spec.Paths {
		for method := range ops {
			if _, ok := seen[method+" "+path]; !ok {
				t.Errorf("openapi.json documents %s %s but no such route exists", method, path)
			}
		}
	}
}

// Team route descriptions state the current readiness contract; stale
// "not ready" wording would contradict the responses.
func TestOpenAPITeamDescriptionsStateReadiness(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatal(err)
	}
	stale := []string{"workflow_ready:false", "workflow_ready is false", "workflow_ready stays false", "MCP assignment tools yet", "are still deferred"}
	teamRoutes := 0
	for path, ops := range spec.Paths {
		if !strings.Contains(path, "/teams/") {
			continue
		}
		for method, op := range ops {
			teamRoutes++
			for _, phrase := range stale {
				if strings.Contains(op.Description, phrase) {
					t.Errorf("%s %s still says %q", method, path, phrase)
				}
			}
		}
	}
	if teamRoutes < 30 {
		t.Fatalf("team routes in the spec: %d", teamRoutes)
	}
	// Delivery is promised only where the hub produces it; withdraw points at the
	// operations that do handle running work.
	for _, path := range []string{"/v1/projects/{p}/teams/{team}/tasks/{task}/edit", "/v1/projects/{p}/teams/{team}/tasks/{task}/finalize"} {
		if d := spec.Paths[path]["post"].Description; strings.Contains(d, "delivers a lifecycle message") || !strings.Contains(d, "deliver no lifecycle message") {
			t.Errorf("%s over-promises delivery: %q", path, d)
		}
	}
	if d := spec.Paths["/v1/projects/{p}/teams/{team}/assignments/{attempt}/withdraw"]["post"].Description; strings.Contains(d, "are unavailable") || !strings.Contains(d, "cancel") || !strings.Contains(d, "recover") {
		t.Errorf("withdraw description: %q", d)
	}
}

// The two task write routes describe the typed reference shape (the
// bodies themselves are deliberately loose objects, so the description
// is the contract the spec carries).
func TestOpenAPIDescribesTypedReferences(t *testing.T) {
	var spec struct {
		Paths map[string]map[string]struct {
			Description string `json:"description"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatal(err)
	}
	for _, rt := range []struct{ path, method string }{{"/v1/projects/{p}/tasks", "post"}, {"/v1/tasks/{id}", "put"}} {
		d := spec.Paths[rt.path][rt.method].Description
		if !strings.Contains(d, "typed references {kind, ref, note?, scope?}") || !strings.Contains(d, "a bare string is refused with 400") {
			t.Errorf("%s %s does not describe typed references: %q", rt.method, rt.path, d)
		}
	}
}

// Every operation enum of a peer credential in the spec, the older single
// operation and both operations lists, lists exactly the operations the
// access store issues, so a schema-conforming client can
// request each of them. The empty value, which the issue body takes as
// absent, is kept apart from the seven names: it is in the issue body's
// operation enum only, and only the issue body's list may be null.
func TestOpenAPIPeerOperationEnumsMatchTheStore(t *testing.T) {
	var spec any
	if err := json.Unmarshal(openAPISpec, &spec); err != nil {
		t.Fatal(err)
	}
	found, lists, emptyOps, nullLists := 0, 0, 0, 0
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			if ops, ok := v["operations"].(map[string]any); ok {
				items, _ := ops["items"].(map[string]any)
				raw, _ := items["enum"].([]any)
				var enum []string
				for _, e := range raw {
					s, _ := e.(string)
					enum = append(enum, s)
				}
				lists++
				if ops["nullable"] == true {
					nullLists++
				}
				if !slices.Equal(enum, access.PeerOperations) {
					t.Errorf("operations item enum %v, the store issues %v", enum, access.PeerOperations)
				}
			}
			if op, ok := v["operation"].(map[string]any); ok {
				if raw, ok := op["enum"].([]any); ok {
					var enum []string
					for _, e := range raw {
						s, _ := e.(string)
						enum = append(enum, s)
					}
					if slices.Contains(enum, access.PeerOperationRedeem) {
						found++
						if len(enum) > 0 && enum[0] == "" {
							emptyOps++
							enum = enum[1:]
						}
						if !slices.Equal(enum, access.PeerOperations) {
							t.Errorf("operation enum %v, the store issues %v", enum, access.PeerOperations)
						}
					}
				}
			}
			// A not clause names properties only to exclude a combination
			// (TestPeerCredentialIssueSpellingsMatchTheSchema judges it); it
			// lists no operations.
			for k, x := range v {
				if k != "not" {
					walk(x)
				}
			}
		case []any:
			for _, x := range v {
				walk(x)
			}
		}
	}
	walk(spec)
	if found == 0 {
		t.Fatal("no peer credential operation enum in the spec")
	}
	// The issue body and the list change each carry an operations list.
	if lists != 2 {
		t.Fatalf("%d peer credential operations lists in the spec, want 2 (issue and change)", lists)
	}
	// The issue body takes an empty operation and a null list as absent;
	// the change body takes neither.
	if emptyOps != 1 || nullLists != 1 {
		t.Fatalf("%d operation enums with the empty value and %d nullable operations lists, want 1 and 1 (the issue body)", emptyOps, nullLists)
	}
}
