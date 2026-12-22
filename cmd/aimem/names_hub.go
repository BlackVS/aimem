package main

// aimem names hub: the commands for a hub's registry of hub names
// (docs/DESIGN-agent-messaging.md, sections 4 and 6). The hub's
// administrator registers, disables and enables a name, with the admin
// credential in a file (--admin-token-file) and the hub's TLS URL (--hub).
// The name's owner sets its key from the agent's machine with the hub user
// token stored for a configured hub (`aimem hub task-token`): the key is
// made and written here, and only its digest is sent. No command prints a
// key, and no command sends one: a claim is the session's (part H3).

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"aimem/internal/adapter"
	"aimem/internal/msgstore"
	"aimem/internal/privatefile"
)

const namesHubUsage = `usage: aimem names hub <command>

A hub's registry of hub names. A hub name is owned by a hub user. The hub's
administrator registers, disables and enables it; its owner sets its key on
the agent's machine, so the key never leaves that machine except in a
session's claim over TLS. Every command speaks to the hub over TLS only.

The administrator's commands take the hub's TLS URL and the admin
credential's file:
  --hub https://HOST:PORT --admin-token-file PATH [--hub-ca-file PATH | --hub-pin sha256-BASE64]

  register NAME --owner USER --client claude-code|codex|opencode --role "one line"
                          register a hub name for the hub user USER (an ID
                          or a name); it has no key until its owner sets one
  disable NAME            refuse the name; its claim ends
  enable NAME             accept the name again; a session claims it anew

The owner's commands use a hub configured on this machine (` + "`aimem hub add`" + `)
and its stored hub user token (` + "`aimem hub task-token`" + `):
  [--hub NAME]            the configured hub (default: the default hub)

  key NAME [--key-file PATH]
                          make a new key, write it into PATH (default:
                          <state root>/names/hub/HUB-ID/NAME.key, HUB being
                          the configured hub's name and ID a short digest
                          of its address) and send the hub its
                          digest; the claim ends, and every claim after it
                          needs this key. The file's first line says whose
                          key it holds; an existing file is replaced only
                          when it is this name's on this hub. Prints the
                          path, never the key

  allow NAME --from SENDER
                          give the hub name SENDER, of another owner, the
                          right to write to your name NAME. The answer is
                          the same whether SENDER is registered: give it
                          only to a name its owner told you of. A right is
                          to the name, whoever is registered as it

Either credential:
  disallow NAME --from SENDER
                          withdraw SENDER's right to write to NAME; what
                          was sent under it stays
  rights [NAME]           the rights on NAME, or on every name you may read
  list                    the hub names you may read: every one for the
                          administrator, your own for a hub user
  show NAME [--before ID | --json]
                          one hub name and the newest events of its history;
                          when older ones are left, its last line gives the
                          ID that --before takes to show them. --json gives
                          its key state to a program as one JSON object
  revoke-key NAME         remove the key; nothing claims the name until its
                          owner sets a key again
`

// errNoHubChannel is a hub of a release without the hub names routes.
var errNoHubChannel = errors.New("this hub's release has no hub names: upgrade the hub to a release with the hub channel")

// hubNamesClient is the client of one names hub command: the identity
// client's transport, with the administrator's or the owner's credential.
type hubNamesClient struct {
	*identityClient
	admin bool
	// hub is the configured hub's name, for the owner's credential.
	hub string
	// noRoutes is the answer for a hub without the command's routes
	// (errNoHubChannel when nil).
	noRoutes error
}

func namesHub(args []string, env namesEnv) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(env.out, namesHubUsage)
		if len(args) == 0 {
			return errors.New("aimem names hub needs a command")
		}
		return nil
	}
	cmd, rest := args[0], args[1:]
	fs := flag.NewFlagSet("names hub "+cmd, flag.ContinueOnError)
	hub := fs.String("hub", "", "")
	tokenFile := fs.String("admin-token-file", "", "")
	caFile := fs.String("hub-ca-file", "", "")
	pin := fs.String("hub-pin", "", "")
	owner := fs.String("owner", "", "")
	client := fs.String("client", "", "")
	role := fs.String("role", "", "")
	keyFile := fs.String("key-file", "", "")
	from := fs.String("from", "", "")
	asJSON := fs.Bool("json", false, "")
	before := fs.String("before", "", "")
	pos, err := parseNames(fs, rest)
	if err != nil {
		return err
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	allowed := map[string][]string{
		"register":   {"owner", "client", "role"},
		"disable":    nil,
		"enable":     nil,
		"key":        {"key-file"},
		"list":       nil,
		"show":       {"json", "before"},
		"revoke-key": nil,
		"allow":      {"from"},
		"disallow":   {"from"},
		"rights":     nil,
	}
	extra, known := allowed[cmd]
	if !known {
		return fmt.Errorf("unknown names hub command %q (aimem names hub help)", cmd)
	}
	for _, f := range []string{"owner", "client", "role", "key-file", "from", "json", "before"} {
		if set[f] && !containsString(extra, f) {
			return fmt.Errorf("names hub %s does not take --%s", cmd, f)
		}
	}
	var name, sender string
	switch {
	case cmd == "list" && len(pos) != 0:
		return errors.New("names hub list takes no NAME")
	case cmd == "rights" && len(pos) == 0:
	case cmd != "list":
		if name, err = hubOneName(pos); err != nil {
			return err
		}
	}
	var beforeID int64
	if set["before"] {
		var ok bool
		if beforeID, ok = msgstore.PositiveNumber(*before); !ok {
			return errors.New("--before takes the ID that names hub show gave for the older events")
		}
		if *asJSON {
			return errors.New("give --before or --json: --json shows no history")
		}
	}
	if cmd == "allow" || cmd == "disallow" {
		if *from == "" {
			return fmt.Errorf("names hub %s needs --from SENDER: the hub name the right is for", cmd)
		}
		if sender, err = hubOneName([]string{*from}); err != nil {
			return fmt.Errorf("--from: %w", err)
		}
		if sender == name {
			return errors.New("a name does not need a right to itself")
		}
	}
	adminCmd := cmd == "register" || cmd == "disable" || cmd == "enable"
	switch {
	case adminCmd && *tokenFile == "":
		return fmt.Errorf("names hub %s is the hub administrator's: give --hub https://HOST:PORT and --admin-token-file PATH", cmd)
	case cmd == "key" && *tokenFile != "":
		return errors.New("names hub key is the owner's: it uses the hub user token stored for a configured hub, never the admin credential")
	case cmd == "allow" && *tokenFile != "":
		return errors.New("names hub allow is the owner's: the hub's administrator does not give a right; it uses the hub user token stored for a configured hub")
	}
	var c *hubNamesClient
	if *tokenFile != "" {
		ic, err := newIdentityClient(*hub, *tokenFile, *caFile, *pin)
		if err != nil {
			return err
		}
		c = &hubNamesClient{identityClient: ic, admin: true}
	} else {
		if *caFile != "" || *pin != "" {
			return errors.New("--hub-ca-file and --hub-pin go with --admin-token-file; a configured hub keeps its own trust (aimem hub add)")
		}
		if c, err = ownerHubClient(env, *hub); err != nil {
			return err
		}
	}
	switch cmd {
	case "register":
		return c.register(env, name, *owner, *client, *role)
	case "disable", "enable":
		return c.setState(env, name, map[string]string{"disable": "disabled", "enable": "active"}[cmd])
	case "key":
		return c.setKey(env, name, *keyFile, *hub)
	case "list":
		return c.list(env)
	case "show":
		if *asJSON {
			return c.showJSON(env, name)
		}
		return c.show(env, name, beforeID)
	case "revoke-key":
		return c.revoke(env, name)
	case "allow":
		return c.allow(env, name, sender)
	case "disallow":
		return c.disallow(env, name, sender)
	case "rights":
		return c.rights(env, name)
	}
	return nil
}

func containsString(list []string, v string) bool {
	for _, s := range list {
		if s == v {
			return true
		}
	}
	return false
}

// hubOneName is the single positional NAME of a hub command: a bare name or
// hub:NAME.
func hubOneName(pos []string) (string, error) {
	if len(pos) != 1 {
		return "", errors.New("give one NAME")
	}
	name := pos[0]
	if reg, rest, ok := strings.Cut(name, ":"); ok {
		if reg != msgstore.RegistryHub {
			return "", fmt.Errorf("the address %s names the registry %s; these commands take a hub name (hub:NAME)", msgstore.Quote(name), msgstore.Quote(reg))
		}
		name = rest
	}
	if err := msgstore.HubReg.ValidName(name); err != nil {
		return "", err
	}
	return name, nil
}

// ownerHubClient is the client for the owner's credential: the configured
// hub named hub (the default hub when empty), its stored hub user token,
// over the strict client (https with the hub's own trust, no proxy, no
// redirect).
func ownerHubClient(env namesEnv, hub string) (*hubNamesClient, error) {
	hubs, def, err := adapter.LoadHubsStrict(env.root)
	if err != nil {
		return nil, fmt.Errorf("no configured hub to use (%v): add one with `aimem hub add`, or give the administrator's --hub URL and --admin-token-file", err)
	}
	if hub == "" {
		if def == "" {
			return nil, errors.New("several hubs are configured and none is the default: name one with --hub NAME")
		}
		hub = def
	}
	h, ok := hubs[hub]
	if !ok {
		return nil, fmt.Errorf("no hub %s is configured (aimem hub list)", msgstore.Quote(hub))
	}
	if h.TaskToken == "" {
		return nil, fmt.Errorf("the hub %s has no hub user token stored: store yours with `aimem hub task-token %s --token-file PATH`", hub, hub)
	}
	client, err := h.StrictClient(adapter.PushTimeout)
	if err != nil {
		return nil, err
	}
	base, err := hubBase(h.URL)
	if err != nil {
		return nil, err
	}
	return &hubNamesClient{identityClient: &identityClient{base: base, token: h.TaskToken, http: client}, hub: hub}, nil
}

// hubBase is the base URL the owner's commands send to (msgstore.HubBase).
func hubBase(raw string) (string, error) {
	if b := msgstore.HubBase(raw); b != "" {
		return b, nil
	}
	return "", fmt.Errorf("the configured hub's URL %s cannot be read", msgstore.Quote(raw))
}

// hubCall is identityClient.call with the hub names routes' one special
// answer: a hub without them. An older hub's mux answers its 404 in plain
// text to the administrator, and its gate refuses an ordinary token's
// request for a route it does not know before any handler: both mean the
// hub's release has no hub names.
func (c *hubNamesClient) hubCall(method, path string, body any, want int, out any) error {
	status, data, err := c.do(method, path, body)
	if err != nil {
		// A command that does not use the answer's body takes a success
		// status it received as the outcome, also when the body was cut.
		if out == nil && status == want {
			return nil
		}
		return err
	}
	noRoutes := errNoHubChannel
	if c.noRoutes != nil {
		noRoutes = c.noRoutes
	}
	if status != want {
		var e struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		decoded := json.Unmarshal(data, &e) == nil
		switch {
		case status == http.StatusNotFound && (!decoded || e.Error == ""):
			return noRoutes
		case status == http.StatusForbidden && decoded && e.Error == "ordinary token is not authorized for this endpoint":
			return noRoutes
		case decoded && e.Error != "":
			msg := e.Error
			if len(msg) > 300 {
				msg = msg[:300] + "..."
			}
			return fmt.Errorf("hub answered %d: %s", status, c.scrub(msg))
		}
		return c.hubRefusal(status, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			if len(data) >= hubAnswerLimit {
				return fmt.Errorf("the hub's answer is larger than the %d MiB this command reads", hubAnswerLimit>>20)
			}
			return fmt.Errorf("unreadable answer from the hub: %w", err)
		}
	}
	return nil
}

func hubNamePath(name, tail string) string {
	return "/v1/hub/names/" + url.PathEscape(name) + tail
}

func (c *hubNamesClient) register(env namesEnv, name, owner, client, role string) error {
	var n msgstore.Name
	if err := c.hubCall(http.MethodPost, "/v1/hub/names", map[string]string{"name": name, "owner": owner, "client": client, "role": role}, http.StatusCreated, &n); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "registered %s for the hub user %s (client %s)\nIt has no key: its owner sets one on the agent's machine with `aimem names hub key %s`.\n", n.Address, n.Owner, n.Client, n.Name)
	return nil
}

func (c *hubNamesClient) setState(env namesEnv, name, state string) error {
	var n msgstore.Name
	if err := c.hubCall(http.MethodPut, hubNamePath(name, "/state"), map[string]string{"state": state}, http.StatusOK, &n); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "%s is %s\n", n.Address, n.State)
	return nil
}

// hubKeysDir is the directory of the hub names' files (msgstore.HubKeysDir).
func hubKeysDir(root string) string { return msgstore.HubKeysDir(root) }

// hubDefaultKeyFile is the default key file of the hub name name on the
// configured hub hub, which the commands reach at base:
// msgstore.HubDir's NAME.key. One name on two hubs has two files. A hub
// whose name is no path part has none, and the command asks for --key-file
// instead.
func hubDefaultKeyFile(root, hub, base, name string) (string, error) {
	dir, err := msgstore.HubDir(root, hub, base)
	if err != nil {
		return "", fmt.Errorf("%v, so this hub name has no default key file: give one with --key-file PATH", err)
	}
	return filepath.Join(dir, name+".key"), nil
}

// hubKeyFile is the key file a key command writes: the given one, absolute,
// or the name's default on this hub; and the default itself.
func hubKeyFile(env namesEnv, hub, base, keyFile, name string) (path, def string, err error) {
	def, defErr := hubDefaultKeyFile(env.root, hub, base, name)
	switch {
	case keyFile == "" && defErr != nil:
		return "", "", defErr
	case keyFile == "":
		return def, def, nil
	case filepath.IsAbs(keyFile):
		path = filepath.Clean(keyFile)
	default:
		if path, err = filepath.Abs(filepath.Join(env.dir, keyFile)); err != nil {
			return "", "", err
		}
	}
	return path, def, nil
}

// hubKeyPlace refuses a key file that belongs to someone else, before any
// key is made: aimem's own directories and temp-file names, a local name's
// default key file, and any place among the hub names' key files other
// than this name's default on this hub. A hub knows neither the local
// names nor another hub's names, so this is the client's to decide.
func hubKeyPlace(env namesEnv, name, path, def string) error {
	root, err := filepath.Abs(env.root)
	if err != nil {
		return err
	}
	addr := "hub:" + name
	for _, d := range []string{filepath.Join(msgstore.KeysDir(root), "bindings"), msgstore.Dir(root)} {
		if inside(d, path) {
			return fmt.Errorf("%s is inside %s, where aimem keeps files of its own; give %s a key file elsewhere", path, d, addr)
		}
	}
	dir, base := filepath.Split(path)
	if tempName(base) {
		return fmt.Errorf("%s has the form of aimem's own temp files (NAME.DIGITS.tmp), which a key command writes and renames; give %s a key file with another name", path, addr)
	}
	if samePath(dir, msgstore.KeysDir(root)) && strings.HasSuffix(strings.ToLower(base), ".key") {
		stem := base[:len(base)-len(".key")]
		if runtime.GOOS == "windows" {
			stem = strings.ToLower(stem)
		}
		if msgstore.ValidName(stem) == nil {
			return fmt.Errorf("%s is the default key file of the local name %s; give %s a key file of its own", path, msgstore.Address(stem), addr)
		}
	}
	if def != "" && samePath(path, def) {
		return nil
	}
	if inside(hubKeysDir(root), path) {
		return fmt.Errorf("%s is among the hub names' default key files, and it is not the one of %s on this hub; give %s a key file elsewhere", path, addr, addr)
	}
	return nil
}

// hubKeyHeader is the first line of a hub name's key file
// (msgstore.HubKeyHeader).
func hubKeyHeader(name, base string) string { return msgstore.HubKeyHeader(name, base) }

// hubKeyDestination refuses, before a key is made or anything is sent, a
// file at path that a key set for name must not replace: anything but
// nothing, or a private regular file of exactly two lines, header and a
// well-formed key. The refusal names the path, never what the file holds.
func hubKeyDestination(path, name, header string) error {
	exists, err := regularOrAbsent(path)
	if err != nil || !exists {
		return err
	}
	if err := privatefile.Check(path); err != nil {
		return fmt.Errorf("the key file is refused: %v; nothing was changed", err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the key file %s cannot be read; nothing was changed", path)
	}
	lines := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	if len(lines) != 2 || lines[0] != header || !msgstore.ValidKey(lines[1]) {
		return fmt.Errorf("%s is not a key file of hub:%s on this hub, so it may hold another name's key; nothing was changed: give another --key-file, or move that file away", path, name)
	}
	return nil
}

func (c *hubNamesClient) setKey(env namesEnv, name, keyFile, hubFlag string) error {
	path, def, err := hubKeyFile(env, c.hub, c.base, keyFile, name)
	if err != nil {
		return err
	}
	if err := hubKeyPlace(env, name, path, def); err != nil {
		return err
	}
	unlock, err := lockKeyFile(path)
	if err != nil {
		return err
	}
	defer unlock()
	// Under the lock no other aimem command writes the file. What is there
	// now is replaced only when it is nothing, or a key file that says it
	// holds this name's key on this hub, whatever its path: the file, not
	// its place, tells whose key it holds.
	header := hubKeyHeader(name, c.base)
	if err := hubKeyDestination(path, name, header); err != nil {
		return err
	}
	// The advice for a key file that could not be put in place: this
	// command again, as it was given, never the local registry's
	// reissue-key, which acts on a local name. It prints no path, so no
	// shell has to read one back.
	again := "run `aimem names hub key " + name + "` again"
	switch {
	case hubFlag != "" && keyFile != "":
		again += ", with the same --hub and --key-file as this time"
	case hubFlag != "":
		again += ", with the same --hub as this time"
	case keyFile != "":
		again += ", with the same --key-file as this time"
	}
	pending := msgstore.PendingHubKeys(path, name, c.base)
	if own := msgstore.KeyTempPath(path); slices.Contains(pending, own) {
		// An earlier command of the same pid left this name's key where
		// this one writes its own. It is replaced like the others, and
		// would otherwise stop the write.
		os.Remove(own)
	}
	var n msgstore.Name
	if err := withNewKey(path, header, again, func(digest string) error {
		return c.hubCall(http.MethodPut, hubNamePath(name, "/key"), map[string]string{"key_digest": digest}, http.StatusOK, &n)
	}); err != nil {
		return err
	}
	// A key command that stopped before its rename left this name's key
	// beside the file. The key set here replaced whatever the hub took
	// from it, and under the lock no command writes one now. Until a key
	// is set, such a file stays: it is what a session start reports.
	for _, p := range msgstore.PendingHubKeys(path, name, c.base) {
		os.Remove(p)
	}
	fmt.Fprintf(env.out, "key set for %s (key generation %d)\nkey file: %s\nThe key is never printed. Keep the file private; a session claims the name with it.\n", n.Address, n.KeyGeneration, path)
	return nil
}

func (c *hubNamesClient) revoke(env namesEnv, name string) error {
	var n msgstore.Name
	if err := c.hubCall(http.MethodDelete, hubNamePath(name, "/key"), nil, http.StatusOK, &n); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "%s has no key: its claim ended, and its owner sets a new key with `aimem names hub key %s`\n", n.Address, n.Name)
	return nil
}

func (c *hubNamesClient) list(env namesEnv) error {
	var names []msgstore.Name
	for after, more := "", true; more; {
		q := url.Values{"limit": {strconv.Itoa(msgstore.HubPageRows)}}
		if after != "" {
			q.Set("after", after)
		}
		// A hub of an earlier release ignores the page and sends no cursor:
		// its answer is the whole list.
		var out struct {
			Names []msgstore.Name `json:"names"`
			Next  string          `json:"next_cursor"`
		}
		if err := c.hubCall(http.MethodGet, "/v1/hub/names?"+q.Encode(), nil, http.StatusOK, &out); err != nil {
			return err
		}
		names = append(names, out.Names...)
		more = out.Next != ""
		if more && (len(out.Names) == 0 || out.Next <= after) {
			return errHubPage
		}
		after = out.Next
	}
	if len(names) == 0 {
		fmt.Fprintln(env.out, "no hub names")
		return nil
	}
	tw := tabwriter.NewWriter(env.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "ADDRESS\tOWNER\tCLIENT\tSTATE\tKEY\tCLAIM\tORIGIN")
	for _, n := range names {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", n.Address, n.Owner, n.Client, n.State, hubKeyState(n), claimState(n), hubOrigin(n))
	}
	return tw.Flush()
}

// hubOrigin is where a hub name came from as the directory shows it: the
// operator's register, a team service's member (with the team's current
// name), or a retired team service. A hub of an earlier release sends no
// origin: its names are all the operator's.
func hubOrigin(n msgstore.Name) string {
	switch n.Origin {
	case msgstore.OriginTeam:
		if n.Team == "" {
			return "team"
		}
		return "team " + n.Team
	case msgstore.OriginRetired:
		return "team (retired)"
	}
	return "operator"
}

// hubKeyState is a hub name's key as a listing shows it: none before its
// owner sets the first one, revoked after a revoke.
func hubKeyState(n msgstore.Name) string {
	switch {
	case n.HasKey:
		return fmt.Sprintf("gen %d", n.KeyGeneration)
	case n.KeyGeneration == 0:
		return "none"
	}
	return "revoked"
}

// hubKeyJSON is a hub name's key as `names hub show --json` gives it to a
// program: state is keyed, none or revoked, as hubKeyState tells them
// apart, and generation is the hub's key generation.
type hubKeyJSON struct {
	State      string `json:"state"`
	Generation int64  `json:"generation"`
}

// showJSON prints the name's record as one JSON object, written whole
// after the hub answered, or nothing.
func (c *hubNamesClient) showJSON(env namesEnv, name string) error {
	var n msgstore.Name
	if err := c.hubCall(http.MethodGet, hubNamePath(name, ""), nil, http.StatusOK, &n); err != nil {
		return err
	}
	key := hubKeyJSON{State: "revoked", Generation: n.KeyGeneration}
	switch {
	case n.HasKey:
		key.State = "keyed"
	case n.KeyGeneration == 0:
		key.State = "none"
	}
	raw, err := json.Marshal(struct {
		Address string     `json:"address"`
		Owner   string     `json:"owner"`
		Client  string     `json:"client"`
		State   string     `json:"state"`
		Key     hubKeyJSON `json:"key"`
	}{n.Address, n.Owner, n.Client, n.State, key})
	if err != nil {
		return err
	}
	_, err = env.out.Write(append(raw, '\n'))
	return err
}

// errHubPage stops a command whose next page would not go on.
var errHubPage = errors.New("the hub's page does not advance: its answer cannot be read to the end")

// oneLine is s with each line break and control character written as an
// escape. The label of an administrator's token is any text, and a history
// names it, so without this an event could print a line of its own.
func oneLine(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r == '\t' || msgstore.IsLineBreak(r) {
			q := strconv.QuoteRuneToASCII(r)
			b.WriteString(q[1 : len(q)-1])
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// hubShowEvents is the most events of a history show prints: a page of
// long ones ends earlier.
const hubShowEvents = 50

// show prints the name's state, then the newest events of its history, or
// those before the event before. The state is printed before the history is
// asked for, so nothing about the history hides it. Its lines are read by
// other programs (aicrew's launcher takes the one line that begins with
// key:), so they stay as they are, and no later line begins with key:.
func (c *hubNamesClient) show(env namesEnv, name string, before int64) error {
	var n msgstore.Name
	if err := c.hubCall(http.MethodGet, hubNamePath(name, ""), nil, http.StatusOK, &n); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "%s\n  owner:   %s\n  client:  %s\n  role:    %s\n  state:   %s\n  key:     %s\n  claim:   %s\n  origin:  %s\n", n.Address, n.Owner, n.Client, n.Role, n.State, hubKeyState(n), claimState(n), hubOrigin(n))
	q := url.Values{"limit": {strconv.Itoa(hubShowEvents)}}
	if before > 0 {
		q.Set("before", strconv.FormatInt(before, 10))
	}
	var ev struct {
		Events []msgstore.Event `json:"events"`
		Next   *int64           `json:"next_cursor"`
	}
	if err := c.hubCall(http.MethodGet, hubNamePath(name, "/events?"+q.Encode()), nil, http.StatusOK, &ev); err != nil {
		return fmt.Errorf("the history of %s: %w", n.Address, err)
	}
	var next int64
	if ev.Next == nil {
		// A hub of an earlier release: the whole history, oldest first.
		slices.Reverse(ev.Events)
	} else if next = *ev.Next; next < 0 || next > 0 && (len(ev.Events) == 0 || before > 0 && next >= before) {
		return errHubPage
	}
	fmt.Fprintln(env.out, "history:")
	for _, e := range ev.Events {
		line := fmt.Sprintf("  %s  %s  %s", e.At, e.Action, e.Actor)
		if e.Detail != "" {
			line += "  " + e.Detail
		}
		fmt.Fprintln(env.out, oneLine(line))
	}
	if next > 0 {
		fmt.Fprintf(env.out, "older events: run this command again with --before %d\n", next)
	}
	return nil
}

// errNoHubRights is a hub of a release without the rights between owners.
var errNoHubRights = errors.New("this hub's release has no rights between owners: upgrade the hub to a release with them")

func (c *hubNamesClient) allow(env namesEnv, name, sender string) error {
	c.noRoutes = errNoHubRights
	var r msgstore.Right
	if err := c.hubCall(http.MethodPut, hubNamePath(name, "/rights/"+url.PathEscape(sender)), nil, http.StatusOK, &r); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "%s may write to %s (given %s)\nThe right is to the name, whoever is registered as it; withdraw it with `aimem names hub disallow %s --from %s`.\n", r.Sender, r.Name, r.GivenAt, name, sender)
	return nil
}

func (c *hubNamesClient) disallow(env namesEnv, name, sender string) error {
	c.noRoutes = errNoHubRights
	if err := c.hubCall(http.MethodDelete, hubNamePath(name, "/rights/"+url.PathEscape(sender)), nil, http.StatusOK, nil); err != nil {
		return err
	}
	sender, name = msgstore.HubReg.Address(sender), msgstore.HubReg.Address(name)
	fmt.Fprintf(env.out, "the right of %s to write to %s is withdrawn; what was sent under it stays, and %s still replies in a conversation %s's owner opened with it\n", sender, name, sender, name)
	return nil
}

func (c *hubNamesClient) rights(env namesEnv, name string) error {
	c.noRoutes = errNoHubRights
	path := "/v1/hub/rights"
	if name != "" {
		path = hubNamePath(name, "/rights")
	}
	var out struct {
		Rights []msgstore.Right `json:"rights"`
	}
	if err := c.hubCall(http.MethodGet, path, nil, http.StatusOK, &out); err != nil {
		return err
	}
	if len(out.Rights) == 0 {
		fmt.Fprintln(env.out, "no rights")
		return nil
	}
	tw := tabwriter.NewWriter(env.out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(tw, "NAME\tMAY BE WRITTEN TO BY\tGIVEN")
	for _, r := range out.Rights {
		fmt.Fprintf(tw, "%s\t%s\t%s\n", r.Name, r.Sender, r.GivenAt)
	}
	return tw.Flush()
}
