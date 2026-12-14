package clientperm

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
)

// jnode is a JSON value that keeps the order of an object's members, so a
// person's settings file is written back with every member where it was.
// kind is 'o' (object), 'a' (array) or 's' (any scalar, kept as its JSON
// text).
type jnode struct {
	kind  byte
	keys  []string
	vals  []*jnode
	items []*jnode
	lit   []byte
}

func parseJSON(b []byte) (*jnode, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	n, err := parseValue(dec)
	if err != nil {
		return nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return nil, errors.New("trailing data after the JSON value")
	}
	return n, nil
}

func parseValue(dec *json.Decoder) (*jnode, error) {
	tok, err := dec.Token()
	if err != nil {
		return nil, err
	}
	switch t := tok.(type) {
	case json.Delim:
		switch t {
		case '{':
			n := &jnode{kind: 'o'}
			for dec.More() {
				kt, err := dec.Token()
				if err != nil {
					return nil, err
				}
				k, _ := kt.(string)
				v, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				n.keys, n.vals = append(n.keys, k), append(n.vals, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return n, nil
		case '[':
			n := &jnode{kind: 'a'}
			for dec.More() {
				v, err := parseValue(dec)
				if err != nil {
					return nil, err
				}
				n.items = append(n.items, v)
			}
			if _, err := dec.Token(); err != nil {
				return nil, err
			}
			return n, nil
		}
		return nil, errors.New("unexpected delimiter")
	case string:
		return strNode(t), nil
	case json.Number:
		return &jnode{kind: 's', lit: []byte(t)}, nil
	case bool:
		if t {
			return &jnode{kind: 's', lit: []byte("true")}, nil
		}
		return &jnode{kind: 's', lit: []byte("false")}, nil
	case nil:
		return &jnode{kind: 's', lit: []byte("null")}, nil
	}
	return nil, errors.New("unexpected token")
}

func strNode(s string) *jnode { return &jnode{kind: 's', lit: quote(s)} }

// quote encodes s as JSON without HTML escaping, as a person's file and
// Claude Code write it.
func quote(s string) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.Encode(s)
	return bytes.TrimSuffix(buf.Bytes(), []byte{'\n'})
}

// str is the node's value when it is a string.
func (n *jnode) str() (string, bool) {
	if n.kind != 's' || len(n.lit) == 0 || n.lit[0] != '"' {
		return "", false
	}
	var s string
	if json.Unmarshal(n.lit, &s) != nil {
		return "", false
	}
	return s, true
}

// get is the member k of an object, the last one where a key repeats, as
// a JSON reader takes it; nil when absent or n is not an object.
func (n *jnode) get(k string) *jnode {
	if n == nil || n.kind != 'o' {
		return nil
	}
	for i := len(n.keys) - 1; i >= 0; i-- {
		if n.keys[i] == k {
			return n.vals[i]
		}
	}
	return nil
}

// set appends member k (callers set only absent keys).
func (n *jnode) set(k string, v *jnode) {
	n.keys, n.vals = append(n.keys, k), append(n.vals, v)
}

func (n *jnode) del(k string) {
	for i := len(n.keys) - 1; i >= 0; i-- {
		if n.keys[i] == k {
			n.keys = append(n.keys[:i:i], n.keys[i+1:]...)
			n.vals = append(n.vals[:i:i], n.vals[i+1:]...)
			return
		}
	}
}

// layout is how a file is written: its indent unit, its line ending,
// whether it ends in a newline and starts with a BOM. A file in the layout
// Claude Code writes (two spaces, LF, a final newline) comes back byte for
// byte after a change and its undoing.
type layout struct {
	indent, nl string
	final, bom bool
}

func layoutOf(raw []byte) layout {
	l := layout{indent: "  ", nl: "\n", final: true}
	if len(bytes.TrimSpace(raw)) == 0 {
		return l
	}
	l.bom = bytes.HasPrefix(raw, []byte("\xef\xbb\xbf"))
	if bytes.Contains(raw, []byte("\r\n")) {
		l.nl = "\r\n"
	}
	l.final = bytes.HasSuffix(raw, []byte("\n"))
	for _, line := range bytes.Split(raw, []byte("\n")) {
		trimmed := bytes.TrimLeft(line, " \t")
		if len(trimmed) == len(line) || len(bytes.TrimSpace(trimmed)) == 0 {
			continue
		}
		l.indent = string(line[:len(line)-len(trimmed)])
		break
	}
	return l
}

func (l layout) encode(n *jnode) []byte {
	var buf bytes.Buffer
	if l.bom {
		buf.WriteString("\xef\xbb\xbf")
	}
	l.write(&buf, n, 0)
	if l.final {
		buf.WriteString(l.nl)
	}
	return buf.Bytes()
}

func (l layout) write(buf *bytes.Buffer, n *jnode, depth int) {
	pad := func(d int) {
		for range d {
			buf.WriteString(l.indent)
		}
	}
	switch n.kind {
	case 'o':
		if len(n.keys) == 0 {
			buf.WriteString("{}")
			return
		}
		buf.WriteString("{" + l.nl)
		for i, k := range n.keys {
			pad(depth + 1)
			buf.Write(quote(k))
			buf.WriteString(": ")
			l.write(buf, n.vals[i], depth+1)
			if i < len(n.keys)-1 {
				buf.WriteString(",")
			}
			buf.WriteString(l.nl)
		}
		pad(depth)
		buf.WriteString("}")
	case 'a':
		if len(n.items) == 0 {
			buf.WriteString("[]")
			return
		}
		buf.WriteString("[" + l.nl)
		for i, it := range n.items {
			pad(depth + 1)
			l.write(buf, it, depth+1)
			if i < len(n.items)-1 {
				buf.WriteString(",")
			}
			buf.WriteString(l.nl)
		}
		pad(depth)
		buf.WriteString("]")
	default:
		buf.Write(n.lit)
	}
}
