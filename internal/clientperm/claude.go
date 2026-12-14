package clientperm

import (
	"bytes"
	"fmt"
	"io/fs"
	"slices"
	"unicode/utf8"
)

// Claude Code allows one MCP tool with a permissions.allow entry naming it
// in full; mcp__aimem and mcp__aimem__* name every tool of the server.
// Rules are evaluated deny, then ask, then allow, across every settings
// file, so a person's deny or ask rule wins over aimem's allow
// (code.claude.com/docs/en/permissions). aimem writes only the user file:
// project allow rules wait for workspace trust.
func claudeRule(tool string) string { return "mcp__aimem__" + tool }

func claudeCovers(tool string) []string {
	return []string{claudeRule(tool), "mcp__aimem", "mcp__aimem__*"}
}

// claudeDoc is the parsed settings file with what is needed to write it
// back in its own layout.
type claudeDoc struct {
	root   *jnode
	layout layout
	mode   fs.FileMode
	absent bool
	empty  bool
}

func readClaude(path string) (*claudeDoc, error) {
	raw, mode, absent, err := readFile(path)
	if err != nil {
		return nil, err
	}
	d := &claudeDoc{absent: absent, mode: mode}
	body := bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf"))
	d.layout = layoutOf(raw)
	if len(bytes.TrimSpace(body)) == 0 {
		d.empty = !absent
		d.root = &jnode{kind: 'o'}
		return d, nil
	}
	// JSON text is UTF-8 (RFC 8259); the decoder would put U+FFFD in place
	// of other bytes, changing a person's value on the way back.
	if !utf8.Valid(body) {
		return nil, fmt.Errorf("%s is not UTF-8 text; left untouched", path)
	}
	root, err := parseJSON(body)
	if err != nil || root.kind != 'o' {
		return nil, fmt.Errorf("%s is not a JSON object; left untouched", path)
	}
	d.root = root
	if perms := root.get("permissions"); perms != nil {
		if perms.kind != 'o' {
			return nil, fmt.Errorf("%s: permissions is not an object; left untouched", path)
		}
		for _, k := range []string{"allow", "ask", "deny"} {
			if l := perms.get(k); l != nil && l.kind != 'a' {
				return nil, fmt.Errorf("%s: permissions.%s is not a list; left untouched", path, k)
			}
		}
	}
	return d, nil
}

// rules is the string entries of permissions.<kind>.
func (d *claudeDoc) rules(kind string) []string {
	perms := d.root.get("permissions")
	if perms == nil {
		return nil
	}
	l := perms.get(kind)
	if l == nil {
		return nil
	}
	var out []string
	for _, it := range l.items {
		if s, ok := it.str(); ok {
			out = append(out, s)
		}
	}
	return out
}

func claudeState(path string, e *Entry) ClientState {
	s := ClientState{Client: "claude", File: path}
	d, err := readClaude(path)
	if err != nil {
		s.Problem = err.Error()
		return s
	}
	for _, t := range Tools {
		s.Tools = append(s.Tools, claudeToolState(d, e, t))
	}
	return s
}

func claudeToolState(d *claudeDoc, e *Entry, tool string) ToolState {
	covers := claudeCovers(tool)
	match := func(kind string) string {
		for _, r := range d.rules(kind) {
			if slices.Contains(covers, r) {
				return r
			}
		}
		return ""
	}
	if r := match("deny"); r != "" {
		return ToolState{Tool: tool, State: StateOwnWin, Detail: fmt.Sprintf("your deny rule %q wins", r)}
	}
	if r := match("ask"); r != "" {
		return ToolState{Tool: tool, State: StateOwnWin, Detail: fmt.Sprintf("your ask rule %q wins", r)}
	}
	allow := d.rules("allow")
	rule := claudeRule(tool)
	if slices.Contains(allow, rule) {
		if e != nil && slices.Contains(e.Wrote, rule) {
			// The person's own allow beside aimem's: a second equal entry, or
			// a rule naming every aimem tool. Revoke leaves it.
			own := ""
			if n := countOf(allow, rule); n > 1 {
				own = rule
			}
			for _, r := range allow {
				if r != rule && slices.Contains(covers, r) {
					own = r
				}
			}
			if own != "" {
				return ToolState{Tool: tool, State: StateBoth, Detail: fmt.Sprintf("%s, and your own %q", rule, own)}
			}
			return ToolState{Tool: tool, State: StateAimem, Detail: rule}
		}
		return ToolState{Tool: tool, State: StateOwn, Detail: rule}
	}
	if r := match("allow"); r != "" {
		return ToolState{Tool: tool, State: StateOwn, Detail: r}
	}
	return ToolState{Tool: tool, State: StateNotSet}
}

func claudeAllow(path string, old *Entry) (*Entry, *edit, error) {
	d, err := readClaude(path)
	if err != nil {
		return nil, nil, err
	}
	e := &Entry{Answer: "yes", File: path}
	if old != nil && old.File == path {
		e.Wrote, e.Created, e.Prior = slices.Clone(old.Wrote), slices.Clone(old.Created), old.Prior
	}
	var add []string
	for _, t := range Tools {
		if claudeToolState(d, e, t).State == StateNotSet {
			add = append(add, claudeRule(t))
		}
	}
	if len(add) == 0 {
		return e, nil, nil
	}
	if readOnly(d.mode) && !d.absent {
		return nil, nil, fmt.Errorf("%s is read-only; left untouched", path)
	}
	switch {
	case d.absent && len(e.Wrote) == 0:
		e.Prior = "absent"
	case d.empty && len(e.Wrote) == 0:
		e.Prior = "empty"
	}
	perms := d.root.get("permissions")
	if perms == nil {
		perms = &jnode{kind: 'o'}
		d.root.set("permissions", perms)
		e.Created = union(e.Created, []string{"permissions"})
	}
	allow := perms.get("allow")
	if allow == nil {
		allow = &jnode{kind: 'a'}
		perms.set("allow", allow)
		e.Created = union(e.Created, []string{"permissions.allow"})
	}
	for _, r := range add {
		allow.items = append(allow.items, strNode(r))
	}
	e.Wrote = union(e.Wrote, add)
	return e, &edit{path: path, data: d.layout.encode(d.root), mode: d.mode}, nil
}

func claudeRevoke(path string, old *Entry) (*Entry, *edit, error) {
	e := &Entry{Answer: "no", File: path}
	if old == nil || len(old.Wrote) == 0 {
		return e, nil, nil
	}
	if old.File != path {
		return nil, nil, fmt.Errorf("aimem wrote its entries to %s, not %s; set the same AIMEM_CLAUDE_SETTINGS to remove them", old.File, path)
	}
	d, err := readClaude(path)
	if err != nil {
		return nil, nil, err
	}
	if d.absent {
		return e, nil, nil
	}
	perms := d.root.get("permissions")
	var allow *jnode
	if perms != nil {
		allow = perms.get("allow")
	}
	changed := false
	if allow != nil {
		for _, r := range old.Wrote {
			// aimem appended its rules, so the last equal entry is its own.
			for i := len(allow.items) - 1; i >= 0; i-- {
				if s, ok := allow.items[i].str(); ok && s == r {
					allow.items = slices.Delete(allow.items, i, i+1)
					changed = true
					break
				}
			}
		}
		if len(allow.items) == 0 && slices.Contains(old.Created, "permissions.allow") {
			perms.del("allow")
		}
	}
	if perms != nil && len(perms.keys) == 0 && slices.Contains(old.Created, "permissions") {
		d.root.del("permissions")
	}
	if !changed {
		return e, nil, nil
	}
	if readOnly(d.mode) {
		return nil, nil, fmt.Errorf("%s is read-only; left untouched", path)
	}
	if len(d.root.keys) == 0 {
		switch old.Prior {
		case "absent":
			return e, &edit{path: path, remove: true}, nil
		case "empty":
			return e, &edit{path: path, data: []byte{}, mode: d.mode}, nil
		}
	}
	return e, &edit{path: path, data: d.layout.encode(d.root), mode: d.mode}, nil
}

func countOf(list []string, s string) int {
	n := 0
	for _, x := range list {
		if x == s {
			n++
		}
	}
	return n
}
