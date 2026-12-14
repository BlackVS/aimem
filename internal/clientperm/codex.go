package clientperm

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"reflect"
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

// codexBOM is UTF-8's byte-order mark, which a config.toml may start with.
var codexBOM = []byte("\xef\xbb\xbf")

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
	if _, err := toml.NewDecoder(bytes.NewReader(bytes.TrimPrefix(raw, codexBOM))).Decode(&cfg); err != nil {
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
		case mode == "approve" && e != nil && slices.Contains(e.Wrote, tool) && def == "approve":
			// The person's server-wide approval also allows it, and revoke
			// leaves that.
			return ToolState{Tool: tool, State: StateBoth, Detail: codexTable(tool) + `, and your own default_tools_approval_mode = "approve"`}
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
	if err := codexExtendable(bytes.TrimPrefix(d.raw, codexBOM), d.server); err != nil {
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
	// Nothing else may change: the new file parses to the old one plus
	// exactly aimem's tables.
	if !codexSameBut(out, d.raw, add) {
		return nil, nil, fmt.Errorf("%s: adding aimem's tables would change more than those tables; left untouched", path)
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
	server, err := codexServer(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %v; left untouched", path, err)
	}
	// The tables to remove: those aimem wrote that still approve. A table a
	// person set to another mode, or removed, is theirs and stays as it is.
	var live []string
	for _, t := range old.Wrote {
		if tt, ok := codexToolTable(server, t); ok && tt["approval_mode"] == "approve" {
			live = append(live, t)
		}
	}
	if len(live) == 0 {
		return e, nil, nil
	}
	// A removal is committed only when the file it leaves parses to the old
	// file minus exactly those tables (no key of a person's moves to
	// another table, and no string or other value changes), and is the old
	// file with only aimem's own lines taken out, which also guards the
	// lines that carry no value, such as a person's comment.
	// Every line scan reads the text without a byte-order mark, which stays
	// the file's first bytes in what is written.
	text := bytes.TrimPrefix(raw, codexBOM)
	bom := raw[:len(raw)-len(text)]
	for _, cand := range [][]byte{codexDropBlocks(text, old.Blocks), codexDropTables(text, live)} {
		if cand != nil && codexSameBut(text, cand, live) && codexOnlyAimemLinesRemoved(text, cand, old.Wrote) {
			if readOnly(mode) {
				return nil, nil, fmt.Errorf("%s is read-only; left untouched", path)
			}
			return e, &edit{path: path, data: append(slices.Clone(bom), cand...), mode: mode}, nil
		}
	}
	var heads []string
	for _, t := range live {
		heads = append(heads, codexTable(t))
	}
	return nil, nil, fmt.Errorf("%s: aimem's tables %s were changed after aimem wrote them, so they cannot be removed safely; left untouched, remove them by hand", path, strings.Join(heads, " and "))
}

// codexOnlyAimemLinesRemoved reports whether after is before with whole
// lines removed, each removed run made only of aimem's comment line, the
// header of a recorded tool's table, a line setting approval_mode to
// approve below such a header in the same run, and blank lines, with at
// least one line that is not blank.
func codexOnlyAimemLinesRemoved(before, after []byte, tools []string) bool {
	b, a := codexLines(before), codexLines(after)
	j := 0
	var run []string
	runOK := func() bool {
		if len(run) == 0 {
			return true
		}
		inTable, mark := false, false
		for _, l := range run {
			t := strings.TrimSpace(l)
			switch {
			case t == "":
			case t == codexComment:
				mark = true
			case slices.ContainsFunc(tools, func(tool string) bool { return codexHeaderKey(l) == "mcp_servers.aimem.tools."+tool }):
				inTable, mark = true, true
			case inTable && codexApproveLine(t):
				mark = true
			default:
				return false
			}
		}
		return mark
	}
	for _, l := range b {
		// The last line of a file that had no final newline got one when
		// aimem appended after it; giving the file back takes it off again.
		last := j == len(a)-1 && !strings.HasSuffix(a[j], "\n") && strings.TrimRight(l, "\r\n") == a[j]
		if j < len(a) && (l == a[j] || last) {
			if !runOK() {
				return false
			}
			run, j = nil, j+1
			continue
		}
		run = append(run, l)
	}
	return j == len(a) && runOK()
}

// codexLines splits a file into its lines, each with its line ending.
func codexLines(raw []byte) []string {
	lines := strings.SplitAfter(string(raw), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

// codexApproveLine: the line sets exactly approval_mode = "approve", in any
// quoting, with an optional comment.
func codexApproveLine(line string) bool {
	var kv map[string]any
	_, err := toml.Decode(line, &kv)
	return err == nil && len(kv) == 1 && kv["approval_mode"] == "approve"
}

func codexBareLine(line string) bool {
	t := strings.TrimSpace(line)
	return t == "" || strings.HasPrefix(t, "#")
}

// codexDropBlocks removes the exact text blocks aimem appended, the last
// occurrence of each, where nothing but blank lines and comments follows a
// block up to the next table header: a key a person added after it belongs
// to aimem's last table and would otherwise land in the table above.
func codexDropBlocks(raw []byte, blocks []string) []byte {
	s := string(raw)
	for i := len(blocks) - 1; i >= 0; i-- {
		at := strings.LastIndex(s, blocks[i])
		if at < 0 || !codexBareUntilHeader(s[at+len(blocks[i]):]) {
			return nil
		}
		s = s[:at] + s[at+len(blocks[i]):]
	}
	return []byte(s)
}

func codexBareUntilHeader(rest string) bool {
	for _, l := range strings.Split(rest, "\n") {
		l = strings.TrimSpace(l)
		if strings.HasPrefix(l, "[") {
			return true
		}
		if l != "" && !strings.HasPrefix(l, "#") {
			return false
		}
	}
	return true
}

// codexDropTables removes each tool's table by its header, in whatever form
// the header is written (spaces, quoted key parts, a trailing comment),
// where the table's body parses to exactly approval_mode = "approve". The
// last such header is taken, since aimem appended its tables; aimem's
// comment line goes with them. It returns
// nil when a table cannot be found in that form.
func codexDropTables(raw []byte, tools []string) []byte {
	lines := strings.SplitAfter(string(raw), "\n")
	drop := make([]bool, len(lines))
	for _, t := range tools {
		head := -1
		for i, l := range lines {
			if codexHeaderKey(l) == "mcp_servers.aimem.tools."+t {
				head = i
			}
		}
		if head < 0 {
			return nil
		}
		end := len(lines)
		for i := head + 1; i < len(lines); i++ {
			if strings.HasPrefix(strings.TrimSpace(lines[i]), "[") {
				end = i
				break
			}
		}
		// Blank and comment lines right before the next header (or the end)
		// introduce what follows; they stay.
		for end > head+1 && codexBareLine(lines[end-1]) {
			end--
		}
		var body map[string]any
		if _, err := toml.Decode(strings.Join(lines[head+1:end], ""), &body); err != nil ||
			len(body) != 1 || body["approval_mode"] != "approve" {
			return nil
		}
		for i := head; i < end; i++ {
			drop[i] = true
		}
	}
	// aimem's comment line goes with its tables, also where it now stands
	// above a table that a person kept in another mode.
	for i, l := range lines {
		if strings.TrimRight(l, "\r\n") == codexComment {
			drop[i] = true
		}
	}
	var b strings.Builder
	for i, l := range lines {
		if !drop[i] {
			b.WriteString(l)
		}
	}
	return []byte(b.String())
}

// codexSameBut reports whether after parses to before with exactly the
// given tools' tables of aimem's server removed (a tools table left empty
// counts as removed), and nothing else changed.
func codexSameBut(before, after []byte, tools []string) bool {
	var b, a map[string]any
	if _, err := toml.Decode(string(bytes.TrimPrefix(before, codexBOM)), &b); err != nil {
		return false
	}
	if _, err := toml.Decode(string(bytes.TrimPrefix(after, codexBOM)), &a); err != nil {
		return false
	}
	codexWithout(b, tools)
	codexWithout(a, nil)
	return reflect.DeepEqual(b, a)
}

func codexWithout(cfg map[string]any, tools []string) {
	servers, _ := cfg["mcp_servers"].(map[string]any)
	server, _ := servers["aimem"].(map[string]any)
	tt, ok := server["tools"].(map[string]any)
	if !ok {
		return
	}
	for _, t := range tools {
		delete(tt, t)
	}
	if len(tt) == 0 {
		delete(server, "tools")
	}
}

// codexHeaderKey is the dotted key of a table header line, its parts
// unquoted, or "" for a line that is not a [table] header.
func codexHeaderKey(line string) string {
	m := codexHeader.FindStringSubmatch(strings.TrimRight(line, "\r\n"))
	if m == nil {
		return ""
	}
	var parts []string
	for _, part := range strings.Split(m[1], ".") {
		parts = append(parts, strings.Trim(strings.TrimSpace(part), `"'`))
	}
	return strings.Join(parts, ".")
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
		if k := codexHeaderKey(line); k != "" {
			headers[k] = true
		}
	}
	if !headers["mcp_servers.aimem"] {
		return errors.New("aimem's server is not written as its own [mcp_servers.aimem] table")
	}
	if tools, ok := server["tools"].(map[string]any); ok {
		if headers["mcp_servers.aimem.tools"] {
			return errors.New("its tools are written as one [mcp_servers.aimem.tools] table")
		}
		// An empty tools table with no header of its own is `tools = {}`, a
		// closed inline table that no [..tools.x] header may extend.
		if len(tools) == 0 {
			return errors.New("its tools are written as an inline table")
		}
		for name := range tools {
			if !headers["mcp_servers.aimem.tools."+name] {
				return fmt.Errorf("its tool %q is not written as its own table", name)
			}
		}
	}
	return nil
}
