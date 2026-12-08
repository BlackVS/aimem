package clientperm

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"regexp"
	"slices"
	"strings"

	"github.com/BurntSushi/toml"
)

// Codex approves one MCP tool with approval_mode = "approve" in the table
// [mcp_servers.<server>.tools.<tool>] of config.toml (the configuration
// reference's per-tool key). aimem never writes the server-wide
// default_tools_approval_mode, which would approve every aimem tool; a
// person's own is reported as theirs.
func codexTable(tool string) string { return "[mcp_servers.aimem.tools." + tool + "]" }

const codexComment = "# aimem permissions: a session may call aimem's send and find without asking; `aimem permissions revoke codex` removes this"

// codexDoc is config.toml read for a state or a change.
type codexDoc struct {
	raw    []byte
	mode   fs.FileMode
	server map[string]any
}

func readCodex(path string) (*codexDoc, error) {
	raw, mode, absent, err := readFile(path)
	if err != nil {
		return nil, err
	}
	if absent {
		return nil, fmt.Errorf("%s does not exist: aimem's MCP server is not registered for Codex", path)
	}
	server, err := codexServer(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %v; left untouched", path, err)
	}
	return &codexDoc{raw: raw, mode: mode, server: server}, nil
}

// codexServer parses config.toml and returns aimem's server table.
func codexServer(raw []byte) (map[string]any, error) {
	var cfg map[string]any
	if _, err := toml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, []byte("\xef\xbb\xbf")))).Decode(&cfg); err != nil {
		return nil, fmt.Errorf("does not parse as TOML (%v)", err)
	}
	servers, _ := cfg["mcp_servers"].(map[string]any)
	server, ok := servers["aimem"].(map[string]any)
	if !ok {
		return nil, fmt.Errorf("aimem's MCP server [mcp_servers.aimem] is not registered")
	}
	return server, nil
}

func codexToolTable(server map[string]any, tool string) (map[string]any, bool) {
	tools, _ := server["tools"].(map[string]any)
	t, ok := tools[tool].(map[string]any)
	return t, ok
}

func codexState(path string, e *Entry) ClientState {
	s := ClientState{Client: "codex", File: path}
	d, err := readCodex(path)
	if err != nil {
		s.Problem = err.Error()
		return s
	}
	for _, t := range Tools {
		s.Tools = append(s.Tools, codexToolState(d.server, e, t))
	}
	return s
}

func codexToolState(server map[string]any, e *Entry, tool string) ToolState {
	def, _ := server["default_tools_approval_mode"].(string)
	if tt, ok := codexToolTable(server, tool); ok {
		mode, _ := tt["approval_mode"].(string)
		switch {
		case mode == "approve" && e != nil && slices.Contains(e.Wrote, tool):
			return ToolState{Tool: tool, State: StateAimem, Detail: codexTable(tool)}
		case mode == "approve":
			return ToolState{Tool: tool, State: StateOwn, Detail: codexTable(tool)}
		case mode != "":
			return ToolState{Tool: tool, State: StateOwnWin, Detail: fmt.Sprintf("your approval_mode %q in %s", mode, codexTable(tool))}
		}
		if def == "approve" {
			return ToolState{Tool: tool, State: StateOwn, Detail: `default_tools_approval_mode = "approve"`}
		}
		return ToolState{Tool: tool, State: StateOwnWin, Detail: "your own table " + codexTable(tool)}
	}
	if def == "approve" {
		return ToolState{Tool: tool, State: StateOwn, Detail: `default_tools_approval_mode = "approve"`}
	}
	if def != "" {
		return ToolState{Tool: tool, State: StateNotSet, Detail: fmt.Sprintf("the server's default_tools_approval_mode is %q", def)}
	}
	return ToolState{Tool: tool, State: StateNotSet}
}

func codexAllow(path string, old *Entry) (*Entry, *edit, error) {
	d, err := readCodex(path)
	if err != nil {
		return nil, nil, err
	}
	e := &Entry{Answer: "yes", File: path}
	if old != nil && old.File == path {
		e.Wrote, e.Blocks = slices.Clone(old.Wrote), slices.Clone(old.Blocks)
	}
	var add []string
	for _, t := range Tools {
		if codexToolState(d.server, e, t).State == StateNotSet {
			add = append(add, t)
		}
	}
	if len(add) == 0 {
		return e, nil, nil
	}
	if readOnly(d.mode) {
		return nil, nil, fmt.Errorf("%s is read-only; left untouched", path)
	}
	nl := "\n"
	if bytes.Contains(d.raw, []byte("\r\n")) {
		nl = "\r\n"
	}
	var b strings.Builder
	if len(d.raw) > 0 && !bytes.HasSuffix(d.raw, []byte("\n")) {
		b.WriteString(nl)
	}
	b.WriteString(nl + codexComment + nl)
	for i, t := range add {
		if i > 0 {
			b.WriteString(nl)
		}
		b.WriteString(codexTable(t) + nl + `approval_mode = "approve"` + nl)
	}
	if err := codexExtendable(d.raw, d.server); err != nil {
		return nil, nil, fmt.Errorf("%s: aimem's tables cannot be added to this file (%v); left untouched", path, err)
	}
	block := b.String()
	out := append(slices.Clone(d.raw), block...)
	// The edit must parse and must set what it says: a server written as an
	// inline table cannot take a new [..tools.x] table, and such a file is
	// left as it was.
	server, err := codexServer(out)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: aimem's tables cannot be added to this file (%v); left untouched", path, err)
	}
	for _, t := range add {
		if tt, ok := codexToolTable(server, t); !ok || tt["approval_mode"] != "approve" {
			return nil, nil, fmt.Errorf("%s: aimem's table for %s would not take effect; left untouched", path, t)
		}
	}
	e.Wrote = union(e.Wrote, add)
	e.Blocks = append(e.Blocks, block)
	return e, &edit{path: path, data: out, mode: d.mode}, nil
}

func codexRevoke(path string, old *Entry) (*Entry, *edit, error) {
	e := &Entry{Answer: "no", File: path}
	if old == nil || len(old.Wrote) == 0 {
		return e, nil, nil
	}
	if old.File != path {
		return nil, nil, fmt.Errorf("aimem wrote its entries to %s, not %s; set the same AIMEM_CODEX_HOME to remove them", old.File, path)
	}
	raw, mode, absent, err := readFile(path)
	if err != nil {
		return nil, nil, err
	}
	if absent {
		return e, nil, nil
	}
	if _, err := codexServer(raw); err != nil {
		return nil, nil, fmt.Errorf("%s: %v; left untouched", path, err)
	}
	s := string(raw)
	for i := len(old.Blocks) - 1; i >= 0; i-- {
		if at := strings.LastIndex(s, old.Blocks[i]); at >= 0 {
			s = s[:at] + s[at+len(old.Blocks[i]):]
		}
	}
	// Codex's own writer may have reformatted the file since: a table aimem
	// wrote that is still there, holding nothing but its approval, is
	// removed by its header.
	for _, t := range old.Wrote {
		s = dropCodexTable(s, t)
	}
	if s == string(raw) {
		return e, nil, nil
	}
	if readOnly(mode) {
		return nil, nil, fmt.Errorf("%s is read-only; left untouched", path)
	}
	if _, err := codexServer([]byte(s)); err != nil {
		return nil, nil, fmt.Errorf("%s: removing aimem's tables would break the file (%v); left untouched", path, err)
	}
	return e, &edit{path: path, data: []byte(s), mode: mode}, nil
}

// dropCodexTable removes the table [mcp_servers.aimem.tools.<tool>] when
// its body is only approval_mode = "approve", blank lines and comments;
// a table with anything else of a person's is kept.
func dropCodexTable(s, tool string) string {
	lines := strings.SplitAfter(s, "\n")
	head := -1
	for i, l := range lines {
		if strings.TrimSpace(l) == codexTable(tool) {
			head = i
			break
		}
	}
	if head < 0 {
		return s
	}
	end, approve := len(lines), false
	for i := head + 1; i < len(lines); i++ {
		l := strings.TrimSpace(lines[i])
		if strings.HasPrefix(l, "[") {
			end = i
			break
		}
		switch {
		case l == "" || strings.HasPrefix(l, "#"):
		case strings.ReplaceAll(l, " ", "") == `approval_mode="approve"`:
			approve = true
		default:
			return s
		}
	}
	if !approve {
		return s
	}
	return strings.Join(lines[:head], "") + strings.Join(lines[end:], "")
}

// codexHeader matches a table header line, with its dotted key's parts.
var codexHeader = regexp.MustCompile(`^\s*\[\s*([^\[\]#]+?)\s*\]\s*(#.*)?$`)

// codexExtendable checks that a new [mcp_servers.aimem.tools.<tool>] table
// is valid TOML in this file. TOML lets no header extend a table written
// inline or by dotted keys, and the parser aimem uses does not refuse
// that, so the shape is checked here: aimem's server must be its own
// [mcp_servers.aimem] table, and every tool table already there must have
// a header of its own.
func codexExtendable(raw []byte, server map[string]any) error {
	headers := map[string]bool{}
	for _, line := range strings.Split(string(raw), "\n") {
		m := codexHeader.FindStringSubmatch(strings.TrimRight(line, "\r"))
		if m == nil {
			continue
		}
		var parts []string
		for _, part := range strings.Split(m[1], ".") {
			parts = append(parts, strings.Trim(strings.TrimSpace(part), `"'`))
		}
		headers[strings.Join(parts, ".")] = true
	}
	if !headers["mcp_servers.aimem"] {
		return errors.New("aimem's server is not written as its own [mcp_servers.aimem] table")
	}
	if tools, ok := server["tools"].(map[string]any); ok {
		if headers["mcp_servers.aimem.tools"] {
			return errors.New("its tools are written as one [mcp_servers.aimem.tools] table")
		}
		for name := range tools {
			if !headers["mcp_servers.aimem.tools."+name] {
				return fmt.Errorf("its tool %q is not written as its own table", name)
			}
		}
	}
	return nil
}
