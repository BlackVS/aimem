package process

// Role files (docs/DESIGN-simple-team.md, section 2): a template whose kind
// is role-NAME holds the rule text of the role NAME and the role it reports
// to. The hub checks them where it stores a selection or a default. A set
// with a bad role file still loads (loadSetFrom does not look), so a set an
// older hub stored costs its members the role and not the whole process;
// who reads a role calls Roles again.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// RoleKindPrefix begins the template kind of every role file.
const RoleKindPrefix = "role-"

// MaxRoleTextBytes bounds a role's text: its decoded lines, each with one
// byte for the line break after it. A session's start text has to hold it
// beside the process and the handoff.
const MaxRoleTextBytes = 1400

const (
	maxRoleName   = 32
	maxRoleEcho   = 64  // bytes of a file's value repeated in a refusal
	maxDecodeEcho = 200 // bytes of the decoder's words repeated in one
	maxRolesNamed = 8   // roles listed in one refusal
)

// The first character is a letter or a digit because the name is also a
// command's argument, where a leading dash reads as a flag.
var roleNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]*$`)

// Role is one role of a process set.
type Role struct {
	ReportsTo string // "" when the role answers to the person
	Text      []string
}

// Roles reads and checks every role file among a set's templates. The files
// are checked first, then whom they report to, each in the order of their
// names; the first failure is the answer.
func Roles(templates map[string]json.RawMessage) (map[string]Role, error) {
	roles := map[string]Role{}
	var names []string
	for kind := range templates {
		if name, ok := strings.CutPrefix(kind, RoleKindPrefix); ok {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		r, err := parseRole(name, templates[RoleKindPrefix+name])
		if err != nil {
			return nil, roleError(name, err)
		}
		roles[name] = r
	}
	for _, name := range names {
		if to := roles[name].ReportsTo; to != "" {
			if _, ok := roles[to]; !ok {
				return nil, roleError(name, fmt.Errorf("reports_to %s is not a role of this set (roles: %s)", echo(to), listed(names, ", ")))
			}
		}
	}
	for _, name := range names {
		if chain, ok := reachesPerson(roles, name); !ok {
			return nil, roleError(name, fmt.Errorf("reports_to never reaches a role that answers to the person: %s", listed(chain, " -> ")))
		}
	}
	return roles, nil
}

// CheckRoles checks the role files of the bundle, which must be a valid set.
func (b *Bundle) CheckRoles() error {
	set, err := b.Set(Ref{Manifest: b.Manifest})
	if err != nil {
		return err
	}
	_, err = Roles(set.Templates)
	return err
}

func roleError(name string, err error) error {
	return fmt.Errorf("role file %s%s: %w (a template whose kind begins with %q is read as a role file; one that is not meant as a role file needs another kind in the manifest)", RoleKindPrefix, name, err, RoleKindPrefix)
}

func parseRole(name string, raw []byte) (Role, error) {
	switch {
	case name == "":
		return Role{}, fmt.Errorf("the name after %q is empty", RoleKindPrefix)
	case !roleNameRE.MatchString(name):
		return Role{}, errors.New("the name must begin with a letter or a digit and hold only lowercase letters, digits, '.', '_' and '-'")
	case len(name) > maxRoleName:
		return Role{}, fmt.Errorf("the name is %d characters, more than %d", len(name), maxRoleName)
	case !utf8.Valid(raw):
		return Role{}, errors.New("the file is not UTF-8")
	}
	var f struct {
		Version   int      `json:"version"`
		Role      string   `json:"role"`
		ReportsTo *string  `json:"reports_to"`
		Text      []string `json:"text"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return Role{}, fmt.Errorf("not a role file: %s", decodeWords(err))
	}
	switch {
	case f.Version != 1:
		return Role{}, fmt.Errorf("version %d is not supported (want 1)", f.Version)
	case f.Role != name:
		return Role{}, fmt.Errorf("the file says role %s", echo(f.Role))
	case f.ReportsTo == nil:
		return Role{}, errors.New(`reports_to is missing; write "" for a role that answers to the person`)
	}
	return Role{ReportsTo: *f.ReportsTo, Text: f.Text}, checkRoleText(f.Text)
}

func checkRoleText(lines []string) error {
	if strings.TrimSpace(strings.Join(lines, "")) == "" {
		return errors.New("the text is empty")
	}
	size := 0
	for i, line := range lines {
		if strings.IndexFunc(line, unicode.IsControl) >= 0 {
			return fmt.Errorf("line %d of the text holds a control character; one entry is one line", i+1)
		}
		size += len(line) + 1
	}
	if size > MaxRoleTextBytes {
		return fmt.Errorf("the text is %d bytes with its line breaks, more than %d", size, MaxRoleTextBytes)
	}
	return nil
}

// reachesPerson follows reports_to from name. ok is false when it comes back
// to a role it passed; chain then ends with that role.
func reachesPerson(roles map[string]Role, name string) (chain []string, ok bool) {
	seen := map[string]bool{}
	for at := name; ; at = roles[at].ReportsTo {
		chain = append(chain, at)
		if seen[at] {
			return chain, false
		}
		seen[at] = true
		if roles[at].ReportsTo == "" {
			return chain, true
		}
	}
}

// decodeWords says what the decoder refused, without this package's types.
func decodeWords(err error) string {
	var te *json.UnmarshalTypeError
	if errors.As(err, &te) {
		where := te.Field
		if where == "" {
			where = "the file"
		}
		return fmt.Sprintf("%s cannot be a JSON %s", where, cut(te.Value, maxDecodeEcho))
	}
	return cut(strings.TrimPrefix(err.Error(), "json: "), maxDecodeEcho)
}

// echo repeats a file's value in a refusal: bounded, and quoted so that a
// control character shows as its escape.
func echo(s string) string {
	short := cutBytes(s, maxRoleEcho)
	if len(short) < len(s) {
		return strconv.Quote(short) + "..."
	}
	return strconv.Quote(s)
}

func cut(s string, n int) string {
	if short := cutBytes(s, n); len(short) < len(s) {
		return short + "..."
	}
	return s
}

// cutBytes is at most the first n bytes of s, ending at a character's end.
func cutBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func listed(names []string, sep string) string {
	if len(names) <= maxRolesNamed {
		return strings.Join(names, sep)
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:maxRolesNamed], sep), len(names)-maxRolesNamed)
}
