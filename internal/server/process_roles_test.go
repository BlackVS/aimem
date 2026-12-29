package server

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"aimem/internal/process"
)

// roleSetFiles is a valid set at m.json with one more template, role-a.
func roleSetFiles(role string) map[string][]byte {
	return map[string][]byte{
		"m.json": []byte(`{"version":1,"handbook":"h.md","templates":{"role-a":"a.json"}}`),
		"h.md":   []byte("rules"),
		"a.json": []byte(role),
	}
}

// Every way a set gets selected or becomes the default checks its role
// files, and a refusal stores nothing: files sent with the selection, a
// digest of a set the hub keeps from before the check, and the default.
func TestRoleFilesAreCheckedWhereASetIsStored(t *testing.T) {
	const good = `{"version":1,"role":"a","reports_to":"","text":["x"]}`
	bad := map[string]struct{ file, want string }{
		"another role":      {`{"version":1,"role":"b","reports_to":"","text":["x"]}`, `the file says role \"b\"`},
		"no reports_to":     {`{"version":1,"role":"a","text":["x"]}`, "reports_to is missing"},
		"a role it lacks":   {`{"version":1,"role":"a","reports_to":"c","text":["x"]}`, `reports_to \"c\" is not a role of this set`},
		"a ring":            {`{"version":1,"role":"a","reports_to":"a","text":["x"]}`, "never reaches a role that answers to the person"},
		"an empty text":     {`{"version":1,"role":"a","reports_to":"","text":[]}`, "the text is empty"},
		"a text too long":   {`{"version":1,"role":"a","reports_to":"","text":["` + strings.Repeat("x", 1400) + `"]}`, "the text is 1401 bytes"},
		"not a role's file": {`{"title":""}`, "not a role file"},
	}
	commit := strings.Repeat("a", 40)
	body := func(m map[string]any) string {
		all := map[string]any{"repo": "https://example.com/p.git", "commit": commit, "manifest": "m.json"}
		for k, v := range m {
			all[k] = v
		}
		raw, _ := json.Marshal(all)
		return string(raw)
	}
	for name, c := range bad {
		t.Run(name, func(t *testing.T) {
			f := newTaskFixture(t)
			db, err := f.reg.Open("alpha")
			if err != nil {
				t.Fatal(err)
			}
			files := roleSetFiles(c.file)
			digest := process.Digest(files)
			refused := func(path, body, says string) {
				t.Helper()
				w := taskReq(t, f.h, "PUT", path, f.admin, "", body)
				if w.Code != 400 || !strings.Contains(w.Body.String(), "role file role-a: ") || !strings.Contains(w.Body.String(), c.want) || !strings.Contains(w.Body.String(), says) {
					t.Fatalf("%s: %d %s", path, w.Code, w.Body)
				}
			}
			empty := func(path string) {
				t.Helper()
				if w := taskReq(t, f.h, "GET", path, f.admin, "", ""); w.Code != 404 {
					t.Fatalf("%s after a refusal: %d %s", path, w.Code, w.Body)
				}
			}
			refused("/v1/projects/alpha/process", body(map[string]any{"files": files}), "nothing stored: ")
			empty("/v1/projects/alpha/process/set")
			refused("/v1/process-default", body(map[string]any{"ref": "v1", "digest": digest, "files": files}), "nothing stored: ")
			empty("/v1/process-default/set")

			// The set as an aimem from before the check stored it.
			raw, _ := json.Marshal(storedSet{Bundle: process.Bundle{Version: 1, Manifest: "m.json", Files: files}})
			if err := db.SetMeta(processSetPrefix+digest, string(raw)); err != nil {
				t.Fatal(err)
			}
			if err := db.SetMeta(processSetsKey, `["`+digest+`"]`); err != nil {
				t.Fatal(err)
			}
			refused("/v1/projects/alpha/process", body(map[string]any{"digest": digest}), "which this hub keeps, is not selected: ")
			empty("/v1/projects/alpha/process/set")
		})
	}

	// The same three ways with a good file.
	f := newTaskFixture(t)
	files := roleSetFiles(good)
	digest := process.Digest(files)
	for _, c := range []struct{ path, body string }{
		{"/v1/projects/alpha/process", body(map[string]any{"files": files})},
		{"/v1/projects/alpha/process", body(map[string]any{"digest": digest, "expected_commit": commit})},
		{"/v1/process-default", body(map[string]any{"ref": "v1", "digest": digest, "files": files})},
	} {
		if w := taskReq(t, f.h, "PUT", c.path, f.admin, "", c.body); w.Code != 200 {
			t.Fatalf("%s %s: %d %s", c.path, c.body, w.Code, w.Body)
		}
	}
	// The check cannot be made for a set the hub no longer keeps: that is a
	// refusal too, and it names the way out.
	gone := strings.Repeat("0", 64)
	w := taskReq(t, f.h, "PUT", "/v1/projects/alpha/process", f.admin, "", body(map[string]any{"digest": gone, "expected_commit": commit}))
	if w.Code != 400 || !strings.Contains(w.Body.String(), fmt.Sprintf("this hub keeps no set %s; re-import it", gone[:12])) {
		t.Fatalf("a set that is gone: %d %s", w.Code, w.Body)
	}
}
