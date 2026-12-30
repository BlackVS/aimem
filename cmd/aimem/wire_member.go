package main

// aimem wire --member and --members (docs/DESIGN-simple-team.md, section 4;
// docs/MESSAGES.md, "The members of a project"): the operator's one command
// that gives the sessions of a project on this machine their names, roles
// and folders. Everything is checked before the first write. The registry's
// own rules are the local service's (internal/msgstore/members.go); this
// file reads the command line, the process and the files.

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/clientperm"
	"aimem/internal/ident"
	"aimem/internal/msgstore"
	"aimem/internal/process"
	"aimem/internal/processctx"
	"aimem/internal/taskcred"
	"aimem/internal/wiring"
)

const memberForm = "ROLE:NAME:CLIENT:DIR"

// memberFlag collects the values of --member.
type memberFlag []string

func (m *memberFlag) String() string     { return strings.Join(*m, " ") }
func (m *memberFlag) Set(v string) error { *m = append(*m, v); return nil }

// memberEnv is what the command reads and writes, so a test can run it
// against a real service with its own root, home and process.
type memberEnv struct {
	namesEnv
	home  string
	perms clientperm.Paths
	load  func(dir, project, hub string) (*process.Set, error)
	now   func() time.Time
}

func newMemberEnv(w io.Writer) (memberEnv, error) {
	root := stateRoot()
	home, err := os.UserHomeDir()
	if err != nil {
		return memberEnv{}, err
	}
	return memberEnv{
		namesEnv: namesEnv{call: namesSocket, root: root, getenv: os.Getenv, out: w},
		home:     home,
		perms:    clientperm.DefaultPaths(home, root, os.Getenv),
		load: func(dir, project, hub string) (*process.Set, error) {
			return processctx.SetOnHub(dir, root, project, hub)
		},
		now: time.Now,
	}, nil
}

// member is one --member through the command's run.
type member struct {
	role, name, client string
	dir                string // canonical, or the spelling a record or a binding already has
	given              string // DIR as the command line has it
	hub                string // the configured hub the folder belongs to
	reportsTo          string
	reporters          []string // the roles that report to this one, by the process now
	sole               bool
	depth              int // how many roles are above this one

	wasDir   string            // the recorded folder, when it is gone
	binding  *msgstore.Binding // DIR's own binding, when there is one
	goneDirs []string          // folders the name is bound to that are gone
	keyFile  string
	digest   string // "" when there is no key file
	plan     msgstore.MemberResult
	wired    bool // this run wrote wiring into the folder
}

// parseMember reads one ROLE:NAME:CLIENT:DIR, split at its first three
// colons, so that the colon of a Windows drive stays in DIR.
func parseMember(v string) (member, error) {
	p := strings.SplitN(v, ":", 4)
	if len(p) != 4 {
		return member{}, fmt.Errorf("--member %s is not %s", shown(v), memberForm)
	}
	m := member{role: p[0], name: p[1], client: p[2], given: p[3]}
	if m.role == "" {
		return member{}, fmt.Errorf("--member %s has no ROLE", shown(v))
	}
	if err := msgstore.ValidName(m.name); err != nil {
		return member{}, fmt.Errorf("--member %s: %w", shown(v), err)
	}
	if !slices.Contains(msgstore.MemberClients, m.client) {
		return member{}, fmt.Errorf("--member %s: CLIENT is %s, not %s", shown(v), strings.Join(msgstore.MemberClients, " or "), msgstore.Quote(m.client))
	}
	var err error
	m.dir, err = memberDir(m.given)
	if err != nil {
		return member{}, fmt.Errorf("--member of %s: %w", m.name, err)
	}
	return m, nil
}

// memberDir is DIR as an existing directory's canonical path.
func memberDir(given string) (string, error) {
	if given == "" {
		return "", errors.New("DIR is empty")
	}
	if err := swallowed(given); err != nil {
		return "", err
	}
	if given == "~" || strings.HasPrefix(given, "~/") || strings.HasPrefix(given, `~\`) {
		return "", fmt.Errorf("DIR is %s: the shell does not replace ~ after a colon, so write the path out", shown(given))
	}
	abs, err := filepath.Abs(given)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(abs)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("there is no directory %s%s", shown(given), dirHint(given, runtime.GOOS == "windows"))
	case err != nil:
		var pe *os.PathError
		if errors.As(err, &pe) {
			err = pe.Err // without the path, which it repeats as it is
		}
		return "", fmt.Errorf("the directory %s cannot be looked at: %w", shown(given), err)
	case !fi.IsDir():
		return "", fmt.Errorf("%s is not a directory", shown(given))
	}
	dir, err := msgstore.Canonical(abs)
	if err != nil {
		return "", err
	}
	return dir, msgstore.ValidFolder(dir)
}

// swallowed refuses a value that holds a quotation mark, which no Windows
// path does: what stood after it on the command line is in the value too.
func swallowed(v string) error {
	if runtime.GOOS != "windows" || !strings.Contains(v, `"`) {
		return nil
	}
	return fmt.Errorf(`a quotation mark is inside the value %s: Windows PowerShell takes a last backslash and the closing quotation mark for one, and then what follows for a part of DIR. Leave out the last backslash of DIR`, shown(v))
}

// dirHint is what to write instead, for the spellings that Git Bash changes
// or leaves as they are.
func dirHint(given string, windows bool) string {
	switch {
	case windows && len(given) > 2 && given[1] == ':' && isLetter(given[0]) && given[2] != '/' && given[2] != '\\':
		return ": Git Bash takes a backslash outside quotation marks away, so write the path with /, as in " + shown(given[:2]+"/work/demo")
	case windows && len(given) >= 2 && given[0] == '/' && isLetter(given[1]) && (len(given) == 2 || given[2] == '/'):
		return ": Git Bash does not convert a path after a colon, so write " + shown(strings.ToUpper(given[1:2])+":/"+strings.TrimPrefix(given[2:], "/"))
	}
	return ""
}

func isLetter(c byte) bool { return c|0x20 >= 'a' && c|0x20 <= 'z' }

// shown is a value of the command line as a refusal repeats it: as it is
// when it is short and plain, else quoted and cut.
func shown(v string) string {
	plain := v != "" && len(v) <= 300
	for _, r := range v {
		plain = plain && r >= ' ' && r != 0x7f && !msgstore.IsLineBreak(r) && r != '\ufffd'
	}
	if plain {
		return v
	}
	return msgstore.Quote(v)
}

// sameFolder reports whether two paths are one directory, whatever their
// spelling: letter case on Windows, or a link.
func sameFolder(a, b string) bool {
	if a == b {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return false
	}
	fb, err := os.Stat(b)
	return err == nil && os.SameFile(fa, fb)
}

// folderGone reports whether a folder is not there any more. A folder that
// cannot be looked at, one on a drive that is not attached included, is not
// known to be gone.
func folderGone(dir string) bool {
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if vol := filepath.VolumeName(dir); vol != "" {
		if _, err := os.Stat(vol + string(filepath.Separator)); err != nil {
			return false
		}
	}
	return true
}

// memberOptions are wire's own flags that --member reads.
type memberOptions struct {
	project, hub string
	check        bool
}

// wireMember is `aimem wire --member`.
func wireMember(values []string, o memberOptions, env memberEnv) error {
	ms, err := parseMembers(values)
	if err != nil {
		return err
	}
	if o.project == "" {
		return errors.New("--member needs the project: -p PROJECT")
	}
	if err := ident.CheckProjectName(o.project); err != nil {
		return err
	}
	if o.hub != "" {
		if err := ident.CheckHubName(o.hub); err != nil {
			return err
		}
	}
	if err := memberHubs(ms, o, env); err != nil {
		return err
	}
	if err := memberRoles(ms, o, env); err != nil {
		return err
	}
	if err := planMembers(ms, o, env); err != nil {
		return err
	}
	if o.check {
		return checkMembers(ms, o, env)
	}
	return setUpMembers(ms, o, env)
}

func parseMembers(values []string) ([]*member, error) {
	var ms []*member
	for _, v := range values {
		m, err := parseMember(v)
		if err != nil {
			return nil, err
		}
		for _, o := range ms {
			if o.name == m.name {
				return nil, fmt.Errorf("the name %s is given twice", m.name)
			}
			if sameFolder(o.dir, m.dir) {
				return nil, fmt.Errorf("%s and %s have one folder, %s: each member has a folder of its own", o.name, m.name, m.dir)
			}
			// Wiring the one would make the other a folder inside a wired
			// checkout, which is not wired.
			if top := ident.CheckoutDir(m.dir); top != "" && top == ident.CheckoutDir(o.dir) && (inside(o.dir, m.dir) || inside(m.dir, o.dir)) {
				return nil, fmt.Errorf("the folders of %s and %s are one inside the other in the checkout %s: give each member a checkout or a worktree of its own", o.name, m.name, top)
			}
			for _, p := range [][2]*member{{o, &m}, {&m, o}} {
				if main, in := p[0], p[1]; insideWorktreeOf(main.dir, in.dir) {
					return nil, fmt.Errorf("%[1]s has the main checkout %[2]s, and the folder of %[3]s, %[4]s, is inside a linked worktree of it, which it governs once it is wired: give %[3]s the worktree's top, %[5]s", main.name, main.dir, in.name, in.dir, ident.CheckoutDir(in.dir))
				}
			}
		}
		ms = append(ms, &m)
	}
	return ms, nil
}

// insideWorktreeOf reports whether dir is below the top of a linked worktree
// whose main checkout is main. Wired, main governs the whole worktree, and
// only its top is wired then. A folder that has an .aimem.json already is no
// exception, as for two nested folders of one checkout.
func insideWorktreeOf(main, dir string) bool {
	top := ident.CheckoutDir(dir)
	return top != "" && !sameFolder(top, dir) && sameFolder(ident.MainCheckout(dir), main)
}

// memberHubs finds the hub each folder belongs to and refuses a folder that
// cannot be wired for this project on it.
func memberHubs(ms []*member, o memberOptions, env memberEnv) error {
	for _, m := range ms {
		hub, _, err := memberFolder(m.dir, o, env)
		if err != nil {
			return err
		}
		m.hub = hub
		if first := ms[0]; m.hub != first.hub {
			return fmt.Errorf("%s belongs to the hub %s and %s to %s: the members of one command are on one hub, so give it with --hub", first.dir, first.hub, m.dir, m.hub)
		}
	}
	return nil
}

// memberFolder is the hub that sessions in dir use for the project once dir
// is wired, and the options to wire it with: a linked worktree of a wired
// checkout takes none.
func memberFolder(dir string, o memberOptions, env memberEnv) (string, wiring.ProjectOptions, error) {
	w := wiring.ProjectOptions{Project: o.project, Hub: o.hub, Home: env.home, StateRoot: env.root}
	// A linked worktree's main checkout is a path that the command line did
	// not give, and what follows repeats it.
	if err := msgstore.ValidFolder(ident.ProjectDir(dir)); err != nil {
		return "", w, fmt.Errorf("%s is governed by another checkout: %w", dir, err)
	}
	gov, linked, err := wiring.ProjectDir(dir, env.home, env.root)
	if err != nil {
		return "", w, err
	}
	pin, err := ident.ProjectPinStrict(dir)
	if err != nil {
		return "", w, fmt.Errorf("the .aimem.json that governs %s: %w", dir, err)
	}
	bound, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return "", w, fmt.Errorf("the .aimem.json that governs %s: %w", dir, err)
	}
	where := filepath.Join(gov, ".aimem.json")
	if linked {
		w.Project, w.Hub = "", ""
		if pin == "" {
			if pin, err = ident.ProjectID(dir); err != nil {
				return "", w, err
			}
		}
	}
	if pin != "" && pin != o.project {
		return "", w, fmt.Errorf("%s belongs to the project %s, by %s, not to %s", dir, pin, where, o.project)
	}
	name := bound
	if name == "" && !linked {
		name = o.hub
	}
	if name, err = memberHub(env.root, name); err != nil {
		return "", w, fmt.Errorf("the process of the project %s, which has the roles, is on its hub, and %w", o.project, err)
	}
	if o.hub != "" && name != o.hub {
		return "", w, fmt.Errorf("%s belongs to the hub %s, by %s, not to %s", dir, name, where, o.hub)
	}
	if err := keepsCredential(dir, pin, bound, o.project, name, env.root); err != nil {
		return "", w, err
	}
	return name, w, nil
}

// keepsCredential refuses a folder that requires a task credential of its
// own when wiring it for project on hub would change what that credential is
// bound to: the folder's project or its hub, which are derived and the
// default where .aimem.json names none (pin and bound are ""). Only the
// requirement is read, not the credential.
func keepsCredential(dir, pin, bound, project, hub, root string) error {
	own, err := taskcred.LocalRequired(dir)
	if err != nil {
		return fmt.Errorf("the .aimem.json that governs %s: %w", dir, err)
	}
	if !own {
		return nil
	}
	if pin == "" {
		if pin, err = ident.ProjectID(dir); err != nil {
			return err
		}
	}
	if bound == "" {
		bound, _ = adapter.ResolveHub(root, "")
	}
	if pin == project && bound == hub {
		return nil
	}
	now := "the hub " + bound
	if bound == "" {
		now = "a default hub, which this machine does not have now"
	}
	return fmt.Errorf("%s requires a task credential of its own, for the project %s on %s, and that credential would not work for the project %s on the hub %s: bind the folder to them first, with `aimem wire -p %s --hub %s` and then `aimem task-token set` there", dir, pin, now, project, hub, project, hub)
}

// memberHub is the configured hub a name means, "" being the default.
func memberHub(root, name string) (string, error) {
	hubs, def, err := adapter.LoadHubsStrict(root)
	if name == "" {
		name = def
	}
	switch {
	case errors.Is(err, os.ErrNotExist) || err == nil && len(hubs) == 0:
		return "", errors.New("no hub is configured on this machine: add it with `aimem hub add`")
	case err != nil:
		return "", fmt.Errorf("this machine's hub list cannot be used: %w", err)
	case name == "":
		return "", errors.New("this machine has several hubs and no default: name the hub with --hub")
	case hubs[name] == nil:
		return "", fmt.Errorf("the hub %s is not configured on this machine: add it with `aimem hub add`", name)
	}
	return name, nil
}

// memberRoles reads the project's process and gives each member its role's
// relation, then puts a lead before those who report to it. The
// roles are the hub's word of now, never a copy's: no command corrects the
// role in a record.
func memberRoles(ms []*member, o memberOptions, env memberEnv) error {
	set, err := env.load(ms[0].dir, o.project, ms[0].hub)
	if err != nil {
		return fmt.Errorf("the process of the project %s cannot be read from the hub %s, so its roles are not known: %w; run the command again when the hub gives it", o.project, ms[0].hub, err)
	}
	roles, err := process.Roles(set.Templates)
	if err != nil {
		return fmt.Errorf("the process of the project %s: %w", o.project, err)
	}
	var names []string
	reporters := map[string][]string{}
	for n, role := range roles {
		names = append(names, n)
		reporters[role.ReportsTo] = append(reporters[role.ReportsTo], n)
	}
	sort.Strings(names)
	for _, m := range ms {
		role, ok := roles[m.role]
		switch {
		case len(roles) == 0:
			return fmt.Errorf("the process of the project %s has no roles, so %s cannot be its %s: select a process set that has them", o.project, m.name, shown(m.role))
		case !ok:
			return fmt.Errorf("the process of the project %s has no role %s, for %s; it has %s", o.project, shown(m.role), m.name, strings.Join(names, ", "))
		}
		m.reportsTo, m.reporters = role.ReportsTo, reporters[m.role]
		m.sole = len(m.reporters) > 0
		// Roles has refused a ring, so this ends.
		for up := role.ReportsTo; up != ""; up = roles[up].ReportsTo {
			m.depth++
		}
	}
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].depth < ms[j].depth })
	return nil
}

// serviceTooOld is said where the local service has no routes for members.
const serviceTooOld = "the local aimem service is older than this command and keeps no member records, so nothing was written: upgrade aimem on this machine and restart `aimem serve`"

// memberCall is one request to the local service. refused is true for an
// answer that says the request was not carried out.
func memberCall(env memberEnv, method, path string, body, v any) (refused bool, err error) {
	code, data, err := env.call(method, path, body)
	if err != nil {
		if errors.Is(err, errSocketUnreachable) {
			err = fmt.Errorf("%w: is `aimem serve` running?", errSocketUnreachable)
		}
		return false, err
	}
	if code >= 200 && code <= 299 {
		return false, json.Unmarshal(data, v)
	}
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(data, &e) != nil || e.Error == "" {
		e.Error = fmt.Sprintf("the local aimem service answered HTTP %d", code)
		if code == http.StatusNotFound || code == http.StatusMethodNotAllowed {
			e.Error = serviceTooOld
		}
	}
	return code < 500, errors.New(e.Error)
}

func memberRecords(env memberEnv) ([]msgstore.Member, error) {
	var out struct {
		Members []msgstore.Member `json:"members"`
	}
	_, err := memberCall(env, http.MethodGet, "/v1/members", nil, &out)
	return out.Members, err
}

// planMembers reads the records, the bindings, the key files and the
// clients' settings, and has the service check every request. It writes
// nothing, and it reports every member that is refused.
func planMembers(ms []*member, o memberOptions, env memberEnv) error {
	recs, err := memberRecords(env)
	if err != nil {
		return err
	}
	binds, err := msgstore.Bindings(env.root)
	if err != nil {
		return err
	}
	var problems []string
	for _, m := range ms {
		if err := planFiles(m, recs, binds, env); err != nil {
			problems = append(problems, err.Error())
		}
	}
	for _, c := range memberClients(ms) {
		if err := planClient(c, env); err != nil {
			problems = append(problems, err.Error())
		}
	}
	if len(problems) == 0 {
		if problems, err = planRecords(ms, o, env); err != nil {
			return err
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return errors.New(strings.Join(problems, "\n") + "\nnothing was written")
}

func planFiles(m *member, recs []msgstore.Member, binds []msgstore.Binding, env memberEnv) error {
	// One directory can have two spellings that both hold (a Windows
	// junction): what is recorded or bound already decides.
	spelled := func(p string) {
		if m.dir != p && sameFolder(m.dir, p) {
			m.dir = p
		}
	}
	for _, b := range binds {
		spelled(b.Checkout)
	}
	for _, r := range recs {
		spelled(r.Dir)
	}
	for _, r := range recs {
		if r.Name == m.name && r.Dir != m.dir {
			if !folderGone(r.Dir) {
				return fmt.Errorf("%s is recorded with the folder %s, not %s, and that folder is there: a member has one folder, and another one is recorded only when it is gone", r.Address, r.Dir, m.dir)
			}
			m.wasDir = r.Dir
		}
	}
	for i, b := range binds {
		here := sameFolder(b.Checkout, m.dir)
		switch {
		case here && b.Name != m.name:
			return fmt.Errorf("%s is bound to %s, not to %s: `aimem names unbind --dir %s` ends that binding", b.Checkout, msgstore.Address(b.Name), msgstore.Address(m.name), quoted(b.Checkout))
		case b.Checkout == m.dir:
			m.binding = &binds[i]
		case !here && b.Name == m.name && folderGone(b.Checkout):
			m.goneDirs = append(m.goneDirs, b.Checkout)
		case !here && b.Name == m.name:
			return fmt.Errorf("%s is bound to another folder as well, %s: a member has one folder, and `aimem names unbind --dir %s` ends that binding", msgstore.Address(m.name), b.Checkout, quoted(b.Checkout))
		}
	}
	m.keyFile = msgstore.DefaultKeyFile(env.root, m.name)
	if m.binding != nil && m.binding.KeyFile != "" {
		m.keyFile = m.binding.KeyFile
	}
	exists, err := regularOrAbsent(m.keyFile)
	if err != nil || !exists {
		return err
	}
	key, err := msgstore.ReadKey(m.keyFile)
	if err == nil && !msgstore.ValidKey(key) {
		err = fmt.Errorf("the key file %s holds no name key", m.keyFile)
	}
	if err != nil {
		return fmt.Errorf("%s: %w: look at that file and move it elsewhere; for a registered name, `aimem names reissue-key %s` then issues a new key", msgstore.Address(m.name), err, m.name)
	}
	m.digest = msgstore.Digest(key)
	return nil
}

// quoted is a value of a printed command as this system's shells take it.
func quoted(v string) string { return quotedFor(v, runtime.GOOS == "windows") }

// quotedFor puts v in quotes unless each character is one that no shell
// acts on. On Windows a last backslash is doubled, or a program reads it and
// the closing quotation mark for a mark; only the root of a share has one.
// Nothing there suits both cmd and PowerShell for %, $ and a backtick.
func quotedFor(v string, windows bool) string {
	acts := func(r rune) bool {
		plain := 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || '0' <= r && r <= '9' || strings.ContainsRune("/:._-+", r)
		return !plain && !(windows && (r == '\\' || r == '~'))
	}
	switch {
	case v != "" && !strings.ContainsFunc(v, acts):
		return v
	case !windows:
		return "'" + strings.ReplaceAll(v, "'", `'\''`) + "'"
	case strings.HasSuffix(v, `\`):
		v += `\`
	}
	return `"` + v + `"`
}

// permClient is the client's name in the permissions commands.
func permClient(client string) string {
	if client == "claude-code" {
		return "claude"
	}
	return client
}

func memberClients(ms []*member) []string {
	var out []string
	for _, m := range ms {
		if !slices.Contains(out, m.client) {
			out = append(out, m.client)
		}
	}
	return out
}

// planClient refuses a client whose permission is known to fail.
func planClient(client string, env memberEnv) error {
	_, err := clientperm.Pending(env.perms, permClient(client))
	if err == nil {
		return nil
	}
	next := "repair that file"
	if client == "codex" {
		next = "the client install of aimem registers its server there (docs/INSTALL-CLIENT.md); for a file it cannot change, repair the file"
	}
	return fmt.Errorf("the permission for %s cannot be written: %w. Next: %s", clientperm.Title(permClient(client)), err, next)
}

func (m *member) request(o memberOptions) msgstore.MemberRequest {
	return msgstore.MemberRequest{Name: m.name, Client: m.client, Project: o.project, Hub: m.hub, Dir: m.dir, Role: m.role,
		ReportsTo: m.reportsTo, Sole: m.sole, KeyDigest: m.digest, WasDir: m.wasDir}
}

// planRecords has the service check the requests, in the order they are
// carried out. It also refuses an agent's session there, unless the run
// only checks.
func planRecords(ms []*member, o memberOptions, env memberEnv) ([]string, error) {
	req := map[string]any{"write": !o.check}
	var rs []msgstore.MemberRequest
	for _, m := range ms {
		rs = append(rs, m.request(o))
	}
	req["members"] = rs
	var out struct {
		Members []msgstore.MemberResult `json:"members"`
	}
	if _, err := memberCall(env, http.MethodPost, "/v1/members/check", req, &out); err != nil {
		return nil, err
	}
	if len(out.Members) != len(ms) {
		return nil, fmt.Errorf("the local aimem service answered for %d members of %d", len(out.Members), len(ms))
	}
	var problems []string
	for i, m := range ms {
		m.plan = out.Members[i]
		switch {
		case m.plan.Refused == "":
		case m.plan.Kind == "key" && m.digest == "" && m.binding == nil:
			problems = append(problems, fmt.Sprintf("%s is registered and its key file is not at %s, and %s has no binding that says where it is: when you have the file, `aimem names bind %s --key-file PATH --dir %s` tells it; else `aimem names reissue-key %s` issues a new key",
				msgstore.Address(m.name), m.keyFile, m.dir, m.name, quoted(m.dir), m.name))
		default:
			problems = append(problems, m.plan.Refused)
		}
	}
	return problems, nil
}

func (m *member) head() string {
	return fmt.Sprintf("%s %s (%s) in %s", m.role, msgstore.Address(m.name), m.client, m.dir)
}

func (m *member) recordText(o memberOptions) string {
	to := "answers to the person"
	if p := m.plan; p.Member.Lead != "" {
		to = "reports to " + msgstore.Address(p.Member.Lead)
		switch {
		case p.FormerLead != "":
			to += ", since " + msgstore.Address(p.FormerLead) + " is disabled"
		case p.LeadOff:
			to += ", which is disabled"
		}
	}
	return fmt.Sprintf("project %s on the hub %s, role %s, %s", o.project, m.hub, m.role, to)
}

func (m *member) step(w io.Writer, name, state string) { fmt.Fprintf(w, "  %-10s %s\n", name, state) }

func wakingText(ws msgstore.WakeSetting, set bool) string {
	switch {
	case ws.On && set:
		return fmt.Sprintf("turned on, at most %d wakes in an hour", ws.PerHour)
	case ws.On:
		return fmt.Sprintf("on as it was, at most %d wakes in an hour", ws.PerHour)
	}
	return fmt.Sprintf("off as it was, last set by %s at %s", ws.UpdatedBy, ws.UpdatedAt)
}

// checkMembers is the report of --check: what is there and what a run
// would write.
func checkMembers(ms []*member, o memberOptions, env memberEnv) error {
	missing, failed := false, false
	state := func(is bool, would string) string {
		if is {
			return "present"
		}
		missing = true
		return "missing: a run would " + would
	}
	for _, m := range ms {
		p := m.plan
		fmt.Fprintln(env.out, m.head())
		m.step(env.out, "key", state(m.digest != "", "make one in "+m.keyFile))
		switch text := m.recordText(o); {
		case p.Registered:
			m.step(env.out, "record", state(false, "register the name: "+text))
		case p.Recorded:
			m.step(env.out, "record", state(false, "adopt the name: "+text))
		case p.Moved:
			m.step(env.out, "record", state(false, "replace the folder "+m.wasDir+", which is gone: "+text))
		case p.FormerLead != "":
			m.step(env.out, "record", state(false, "record the new lead: "+text))
		default:
			m.step(env.out, "record", "present: "+text)
		}
		if p.WakeSet {
			m.step(env.out, "waking", state(false, fmt.Sprintf("turn it on, at most %d wakes in an hour", p.Wake.PerHour)))
		} else {
			m.step(env.out, "waking", wakingText(p.Wake, false))
		}
		_, w, err := memberFolder(m.dir, o, env)
		if err != nil {
			return err
		}
		w.Check = true
		_, bad, todo := wireFolder(m.dir, w, env.out)
		failed, missing = failed || bad, missing || todo
		m.step(env.out, "binding", state(m.binding != nil, "bind "+m.dir+" to "+msgstore.Address(m.name)))
		m.reportGone(env.out)
		pending, _ := clientperm.Pending(env.perms, permClient(m.client))
		m.step(env.out, "permission", state(!pending, "allow send and find without asking, for every session of "+clientperm.Title(permClient(m.client))+" in this account"))
	}
	switch {
	case failed:
		return errors.New("a file of the wiring is in the way; see the failures above")
	case missing:
		return errors.New("not everything is set up; the same command without --check writes what is missing")
	}
	leftForPerson(ms, o, env)
	return nil
}

func (m *member) reportGone(w io.Writer) {
	for _, d := range m.goneDirs {
		fmt.Fprintf(w, "             the binding of %s, which is gone, is left as it is\n", d)
	}
}

// wireFolder wires one folder, or reports it with w.Check, in one line and
// one more for each file that a person has to look at.
func wireFolder(dir string, w wiring.ProjectOptions, out io.Writer) (wrote, failed, missing bool) {
	findings, err := wiring.Wire(dir, w)
	if err != nil {
		fmt.Fprintf(out, "  %-10s fail: %v\n", "wiring", err)
		return false, true, false
	}
	var written, lacking []string
	var look []wiring.Finding
	for _, f := range findings {
		switch {
		case f.Repaired:
			written = append(written, f.File)
		case f.Level == "fail":
			failed = true
			look = append(look, f)
		case w.Check && strings.Contains(f.Fix, "aimem wire"):
			missing = true
			lacking = append(lacking, f.File)
		case f.Level == "warn":
			look = append(look, f)
		}
	}
	line := "present"
	switch {
	case len(written) > 0:
		line = "written: " + fileNames(written)
	case len(lacking) > 0:
		line = "missing: " + fileNames(lacking)
	case failed:
		line = "not complete"
	}
	fmt.Fprintf(out, "  %-10s %s\n", "wiring", line)
	for _, f := range look {
		fmt.Fprintf(out, "             %s %s: %s\n", f.Level, f.File, f.Detail)
		if f.Fix != "" {
			fmt.Fprintf(out, "                  fix: %s\n", f.Fix)
		}
	}
	return len(written) > 0, failed, missing
}

// fileNames names a few files, or two and the number of the others: a new
// folder gets about twenty.
func fileNames(in []string) string {
	var out []string
	for _, v := range in {
		if !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	if len(out) > 4 {
		out = []string{out[0], out[1] + fmt.Sprintf(" and %d more", len(out)-2)}
	}
	return strings.Join(out, ", ")
}

// beforeMemberStep runs before each write of a member's setup; a test ends
// the run there, as an interruption does.
var beforeMemberStep = func(step string) error { return nil }

// setUpMembers carries the checked requests out, one member after the
// other. A step that is there already is not written again.
func setUpMembers(ms []*member, o memberOptions, env memberEnv) error {
	failed := false
	for _, m := range ms {
		fmt.Fprintln(env.out, m.head())
		if err := setUpRecord(m, o, env); err != nil {
			return fmt.Errorf("stopped at %s: %w\nWhat is listed above is in place; the same command finishes the rest", m.name, err)
		}
		bad, err := setUpFolder(m, o, env)
		if err != nil {
			return fmt.Errorf("stopped at %s: %w\nWhat is listed above is in place; the same command finishes the rest", m.name, err)
		}
		failed = failed || bad
	}
	for _, c := range memberClients(ms) {
		if err := beforeMemberStep("permission"); err != nil {
			return err
		}
		if err := setUpPermission(c, env); err != nil {
			fmt.Fprintf(env.out, "%s: %v\n", clientperm.Title(permClient(c)), err)
			failed = true
		}
	}
	leftForPerson(ms, o, env)
	if failed {
		return errors.New("not everything is set up; see the failures above. The same command finishes the rest once they are repaired")
	}
	return nil
}

// setUpRecord is steps 1 and 2: the key file, then the name and its record.
func setUpRecord(m *member, o memberOptions, env memberEnv) error {
	made := false
	if m.digest == "" {
		if err := beforeMemberStep("key"); err != nil {
			return err
		}
		unlock, err := lockKeyFile(m.keyFile)
		if err != nil {
			return err
		}
		defer unlock()
		if m.digest, err = placeNewKey(m.keyFile); err != nil {
			return err
		}
		made = true
	}
	if err := beforeMemberStep("record"); err != nil {
		return err
	}
	refused, err := memberCall(env, http.MethodPut, "/v1/members/"+m.name, m.request(o), &m.plan)
	if err != nil {
		if made && refused {
			os.Remove(m.keyFile)
		}
		return err
	}
	if made {
		m.step(env.out, "key", "written: "+m.keyFile)
	} else {
		m.step(env.out, "key", "present")
	}
	p := m.plan
	switch text := m.recordText(o); {
	case p.Registered:
		m.step(env.out, "record", "the name is registered: "+text)
	case p.Recorded:
		m.step(env.out, "record", "the name is adopted: "+text)
	case p.Moved:
		m.step(env.out, "record", "the folder replaces "+m.wasDir+", which is gone: "+text)
	case p.FormerLead != "":
		m.step(env.out, "record", "the lead is new: "+text)
	default:
		m.step(env.out, "record", "present: "+text)
	}
	m.step(env.out, "waking", wakingText(p.Wake, p.WakeSet))
	if p.WakeSet && m.client == "codex" && codexNote != "" {
		fmt.Fprintln(env.out, "             "+codexNote)
	}
	return nil
}

// placeNewKey makes a key and puts it in place whole. The caller holds the
// key file's lock.
func placeNewKey(path string) (string, error) {
	if fileExists(path) {
		return "", fmt.Errorf("another command has just written the key file %s; run this one again", path)
	}
	key, err := msgstore.NewKey()
	if err != nil {
		return "", err
	}
	tmp, err := msgstore.WriteKeyTemp(path, key)
	if err != nil {
		return "", fmt.Errorf("the key file cannot be written: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return "", fmt.Errorf("the key file cannot be put at %s: %w", path, err)
	}
	return msgstore.Digest(key), nil
}

// setUpFolder is steps 3 and 4: the wiring and the binding. A file of the
// wiring that a person has to repair does not stop the binding.
func setUpFolder(m *member, o memberOptions, env memberEnv) (failed bool, err error) {
	if err := beforeMemberStep("wiring"); err != nil {
		return false, err
	}
	// Read again: the member before may have been this worktree's checkout.
	_, w, err := memberFolder(m.dir, o, env)
	if err != nil {
		return false, err
	}
	m.wired, failed, _ = wireFolder(m.dir, w, env.out)
	if err := beforeMemberStep("binding"); err != nil {
		return failed, err
	}
	switch b, err := msgstore.LoadBinding(env.root, m.dir); {
	case err != nil:
		return failed, err
	case b != nil && b.Name != m.name:
		return failed, fmt.Errorf("%s was bound to %s in the meantime", m.dir, msgstore.Address(b.Name))
	case b != nil:
		m.step(env.out, "binding", "present")
	default:
		if _, _, err := msgstore.SaveBinding(env.root, m.dir, m.name, ""); err != nil {
			return failed, err
		}
		m.step(env.out, "binding", "written: "+m.dir+" acts under "+msgstore.Address(m.name))
	}
	m.reportGone(env.out)
	return failed, nil
}

// setUpPermission is step 5, once for each client: it is the account's.
func setUpPermission(client string, env memberEnv) error {
	c := permClient(client)
	pending, err := clientperm.Pending(env.perms, c)
	if err != nil {
		return err
	}
	if !pending {
		s, err := clientperm.State(env.perms, c)
		if err != nil {
			return err
		}
		fmt.Fprintf(env.out, "permission, present. %s\n", permSummary(s))
		return nil
	}
	s, err := clientperm.Allow(env.perms, c, env.now())
	if err != nil {
		return err
	}
	fmt.Fprintf(env.out, "permission, written for the whole account. %s\n", permSummary(s))
	return nil
}

// withoutLead are the lines for the recorded members that wait for a new
// lead: their recorded one is disabled, and one of ms, which are set up by
// now, has its role in the project on their hub, to which their role still
// reports. A line gives the command to run for the member and does not say
// what comes of it: that command meets rules which are not asked here. It
// names the recorded hub, since a folder's file may name none and the
// default may have changed. When the records cannot be read, the one line
// says so.
func withoutLead(ms []*member, o memberOptions, env memberEnv) []string {
	recs, err := memberRecords(env)
	if err != nil {
		return []string{fmt.Sprintf("run the same command again: it could not be read whether workers still wait for a lead: %v", err)}
	}
	of := map[string]msgstore.Member{}
	for _, r := range recs {
		of[r.Name] = r
	}
	var out []string
	for _, r := range recs {
		was := of[r.Lead]
		if r.State != "active" || r.Project != o.project || r.Lead == "" || was.State == "active" {
			continue
		}
		for _, m := range ms {
			if m.role == was.Role && m.name != r.Lead && m.hub == r.Hub && slices.Contains(m.reporters, r.Role) {
				out = append(out, fmt.Sprintf("%s still has the disabled %s as its lead, and %s has that role now. Run `aimem wire --project %s --hub %s --member %s`",
					r.Address, msgstore.Address(r.Lead), msgstore.Address(m.name), o.project, r.Hub, quoted(strings.Join([]string{r.Role, r.Name, r.Client, r.Dir}, ":"))))
			}
		}
	}
	return out
}

// leftForPerson says what only a person can do now, and only what applies.
func leftForPerson(ms []*member, o memberOptions, env memberEnv) {
	left := withoutLead(ms, o, env)
	start := map[string]string{"claude-code": "claude", "codex": "codex"}
	for _, m := range ms {
		p := m.plan
		switch {
		case p.Holder == "" && m.client == "codex":
			left = append(left, "start codex in "+m.dir+`; when it asks "Hooks need review", choose "Trust all and continue"`,
				`type one line, "check your messages", in that session: a message wakes it only after its first turn`)
		case p.Holder == "":
			left = append(left, "start "+start[m.client]+" in "+m.dir)
		case m.wired:
			left = append(left, "restart the session that holds "+msgstore.Address(m.name)+": this run wrote wiring into "+m.dir+", and a running session keeps its old hooks")
		case p.Recorded || p.FormerLead != "":
			left = append(left, "restart the session that holds "+msgstore.Address(m.name)+", or type /clear in it: a session is told its role and its lead only at its start")
		}
		if !p.Wake.On {
			left = append(left, "waking is off for "+msgstore.Address(m.name)+": `aimem names wake on "+m.name+"` turns it on")
		}
	}
	if slices.Contains(memberClients(ms), "codex") {
		if why := wiring.MissingCodexHooks(filepath.Dir(env.perms.CodexConfig)); why != "" {
			left = append(left, "run the client install of aimem (docs/INSTALL-CLIENT.md): "+why+", so Codex gets no message from other agents")
		}
	}
	if len(left) == 0 {
		fmt.Fprintln(env.out, "Nothing is left for you.")
		return
	}
	fmt.Fprintln(env.out, "Left for you:")
	for _, l := range left {
		fmt.Fprintln(env.out, "  - "+l)
	}
	fmt.Fprintln(env.out, "Then check: aimem names list")
}

// wireMembers is `aimem wire --members`: today's wiring over the folder of
// every recorded member.
func wireMembers(check bool, env memberEnv) error {
	recs, err := memberRecords(env)
	if err != nil {
		return err
	}
	if len(recs) == 0 {
		fmt.Fprintln(env.out, "no members are recorded on this machine; `aimem wire --member` records them")
		return nil
	}
	var dirs []string
	of := map[string][]msgstore.Member{}
	for _, r := range recs {
		if of[r.Dir] == nil {
			dirs = append(dirs, r.Dir)
		}
		of[r.Dir] = append(of[r.Dir], r)
	}
	failed, missing := 0, 0
	for _, d := range dirs {
		active := false
		var names []string
		for _, r := range of[d] {
			active = active || r.State == "active"
			names = append(names, r.Address+" ("+r.Role+" of project "+r.Project+", "+r.State+")")
		}
		fmt.Fprintf(env.out, "%s: %s\n", d, strings.Join(names, ", "))
		if folderGone(d) {
			fmt.Fprintf(env.out, "  %-10s the folder is gone; the record stays\n", "wiring")
			if active {
				failed++
			}
			continue
		}
		_, bad, todo := wireFolder(d, wiring.ProjectOptions{Check: check, Home: env.home, StateRoot: env.root}, env.out)
		if bad {
			failed++
		}
		if todo {
			missing++
		}
	}
	switch {
	case failed > 0:
		return fmt.Errorf("%d of %d folders are not wired; see above", failed, len(dirs))
	case missing > 0:
		return fmt.Errorf("%d of %d folders are not fully wired; `aimem wire --members` writes what is missing", missing, len(dirs))
	case !check:
		fmt.Fprintln(env.out, "A session that is running keeps its old hooks until it is restarted.")
	}
	return nil
}

// memberBindNotes are the lines `aimem names bind` prints when the binding
// it wrote contradicts a member record, one for each direction.
func memberBindNotes(env namesEnv, b *msgstore.Binding) []string {
	recs, err := memberRecords(memberEnv{namesEnv: env})
	if err != nil {
		return []string{"The member records could not be read (" + err.Error() + "), so it is not known whether this binding contradicts one."}
	}
	var out []string
	for _, r := range recs {
		who := r.Address + " is a recorded member, " + r.Role + " of project " + r.Project
		here := sameFolder(r.Dir, b.Checkout)
		switch {
		case r.Name == b.Name && !here:
			out = append(out, who+", and its folder is "+r.Dir+", not this one: `aimem wire --member` refuses a member with two folders.")
		case r.Name != b.Name && here && r.State == "active":
			out = append(out, who+", and this is its folder: a session that starts here now acts under "+msgstore.Address(b.Name)+", and `aimem wire --member` refuses the folder until it is bound to "+r.Address+" again.")
		}
	}
	return out
}
