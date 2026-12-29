package main

// aimem names: the operator's commands for the local registry of names
// (docs/DESIGN-agent-messaging.md, section 4.1; docs/MESSAGES.md). They speak
// to the local service over its socket. A key is made and written here and
// only its digest is sent at registration; the key itself is sent only to
// claim the name. No command prints a key.

import (
	"cmp"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"text/tabwriter"
	"time"

	"aimem/internal/filelock"
	"aimem/internal/msgstore"
)

const namesUsage = `usage: aimem names <command>

The local registry of names for messages between agents on this machine.
A name is the address of a place ("the architect of project X"), not of a
session. Registering a name issues its key into a file; a session claims the
name at its start with that key. The key guards against confusion between
sessions of one OS user, not against a hostile agent of that user, which can
read the key file (docs/MESSAGES.md).

  register NAME --client claude-code|codex|opencode --role "one line"
           [--checkout DIR] [--key-file PATH]
                          register a name and write its key into PATH
                          (default: <state root>/names/NAME.key); prints the
                          path, never the key
  list                    the directory: every name, its state and its claim
  show NAME               one name and its history
  disable NAME            refuse the name; its claim ends, its history stays
  enable NAME             accept the name again; a session claims it anew.
                          Refused while another member has its folder, or
                          holds its role as lead
  reissue-key NAME [--key-file PATH]
                          replace the key; the old key stops working and the
                          claim ends. Without --key-file: the binding's own
                          key file in a checkout bound to NAME, else the
                          default. Never a file that holds another name's key
  revoke-key NAME         remove the key; nobody can claim the name until a
                          new key is issued
  bind NAME [--key-file PATH] [--dir DIR]
                          make NAME this checkout's default name; the binding
                          lives under the state root, never in the checkout
  bind hub:NAME [--hub HUB] [--key-file PATH] [--dir DIR]
                          make the hub name NAME this checkout's hub name, on
                          the configured hub HUB (default: the default hub);
                          its key file defaults to the one that "aimem names
                          hub key NAME" writes. The local service claims it on
                          the hub at a session's start
  unbind [--dir DIR]      remove this checkout's binding
  unbind hub:NAME [--dir DIR]
                          remove this checkout's hub name binding
  claim [NAME] --session ID [--key-file PATH] [--take-over]
                          claim the name for the client session ID; the name
                          is NAME, else $AIMEM_NAME, else the checkout's
                          binding. Claude Code's delivery hook runs this
                          at a session's start, never with --take-over
  status [NAME] [--session ID]
                          whether this session holds the name, and if not,
                          why; the session id is --session, else the one the
                          name's client gives its processes
  wake on NAME            let a message that asks for a reply or is marked
                          important wake NAME's idle session (an operator's
                          command: refused from an agent's session)
  wake off NAME           stop waking NAME's session; any caller may
  wake bound NAME N       at most N wakes of NAME in an hour, 1 to 360
                          (default 20; an operator's command)
  wakes [NAME]            the waking settings and the record of wakes,
                          newest first, without any message text
  wake on|off hub:NAME [--hub HUB]
  wake bound hub:NAME N [--hub HUB]
  wakes hub:NAME [--hub HUB]
                          the same for a hub name whose session runs on this
                          machine, kept here and apart from a local name of
                          the same spelling; wakes also says how the service's
                          asking at the hub goes. HUB defaults to the hub on
                          which a checkout of this machine is bound to the
                          name, else to the default hub
  hub <command>           a hub's registry of hub names over TLS: the
                          administrator registers, the owner sets the key
                          (aimem names hub help)
`

// namesEnv is what the names commands read from their surroundings, so a
// test can run them against a real service with its own root and directory.
type namesEnv struct {
	call   operatorCall
	root   string
	dir    string
	getenv func(string) string
	out    io.Writer
}

func namesCmd(args []string) error {
	dir, err := os.Getwd()
	if err != nil {
		return err
	}
	return runNames(args, namesEnv{call: namesSocket, root: stateRoot(), dir: dir, getenv: os.Getenv, out: os.Stdout})
}

func runNames(args []string, env namesEnv) error {
	if len(args) == 0 || args[0] == "-h" || args[0] == "--help" || args[0] == "help" {
		fmt.Fprint(env.out, namesUsage)
		if len(args) == 0 {
			return errors.New("aimem names needs a command")
		}
		return nil
	}
	cmd, rest := args[0], args[1:]
	switch cmd {
	case "register":
		return namesRegister(rest, env)
	case "list":
		return namesList(rest, env)
	case "show":
		return namesShow(rest, env)
	case "disable", "enable":
		return namesState(cmd, rest, env)
	case "reissue-key":
		return namesReissue(rest, env)
	case "revoke-key":
		return namesRevoke(rest, env)
	case "bind":
		return namesBind(rest, env)
	case "unbind":
		return namesUnbind(rest, env)
	case "claim":
		return namesClaim(rest, env)
	case "status":
		return namesStatus(rest, env)
	case "wake":
		return namesWake(rest, env)
	case "wakes":
		return namesWakes(rest, env)
	case "hub":
		return namesHub(rest, env)
	}
	return fmt.Errorf("unknown names command %q (aimem names help)", cmd)
}

// parseNames parses flags placed before or after the positional arguments.
func parseNames(fs *flag.FlagSet, args []string) ([]string, error) {
	fs.SetOutput(io.Discard)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		args = fs.Args()
		if len(args) == 0 {
			return pos, nil
		}
		pos = append(pos, args[0])
		args = args[1:]
	}
}

// oneName is the single positional NAME of a command, as a bare name.
func oneName(pos []string, optional bool) (string, error) {
	switch {
	case len(pos) == 0 && optional:
		return "", nil
	case len(pos) != 1:
		return "", errors.New("give one NAME")
	}
	return msgstore.ParseAddress(pos[0])
}

// namesSocket is the names commands' call to the local service. It reads
// the whole answer: a name's history and the directory have no bound of
// their own, and the service is the same OS user's.
func namesSocket(method, path string, body any) (int, []byte, error) {
	return socketRequestLimit(method, path, body, 0)
}

// namesDo performs one request and decodes a 2xx answer into v; a refusal
// becomes its reason.
func namesDo(env namesEnv, method, path string, body, v any) error {
	code, data, err := env.call(method, path, body)
	if err != nil {
		if errors.Is(err, errSocketUnreachable) {
			return fmt.Errorf("%w: is `aimem serve` running?", errSocketUnreachable)
		}
		return err
	}
	if code < 200 || code > 299 {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil && e.Error != "" {
			return errors.New(e.Error)
		}
		if code == http.StatusNotFound {
			return errors.New("the local aimem service does not know the names routes: upgrade it and restart `aimem serve`")
		}
		return fmt.Errorf("the local aimem service answered HTTP %d", code)
	}
	if v == nil {
		return nil
	}
	return json.Unmarshal(data, v)
}

func namePath(name string, tail string) string { return "/v1/names/" + url.PathEscape(name) + tail }

func namesRegister(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("register", flag.ContinueOnError)
	client := fs.String("client", "", "claude-code, codex or opencode")
	role := fs.String("role", "", "one line a peer reads in the directory")
	checkout := fs.String("checkout", "", "the checkout the agent works in")
	keyFile := fs.String("key-file", "", "where to write the key")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	name, err := oneName(pos, false)
	if err != nil {
		return err
	}
	if *checkout != "" {
		if *checkout, err = msgstore.Canonical(*checkout); err != nil {
			return err
		}
	}
	path, err := keyFilePath(env, *keyFile, name)
	if err != nil {
		return err
	}
	if err := notAnotherDefault(env, name, path); err != nil {
		return err
	}
	unlock, err := lockKeyFile(path)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("the key file %s already exists; give another --key-file, or remove it first", path)
	}
	var n msgstore.Name
	if err := withNewKey(path, "", "run reissue-key again", func(digest string) error {
		return namesDo(env, http.MethodPost, "/v1/names", msgstore.NewName{
			Name: name, Client: *client, Role: *role, Checkout: *checkout, KeyDigest: digest,
		}, &n)
	}); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "registered %s (client %s)\nkey file: %s\nThe key is never printed. Keep the file private; a session claims the name with it.\n", n.Address, n.Client, path)
	return nil
}

// withNewKey makes a key, writes it beside path, lets send hand its digest
// to the service, and puts the file in place only once the service accepted
// it. The key file is whole or absent, and an earlier key stays in place
// while a reissue is refused. header, when not empty, is a line written
// before the key (a hub name's key file says whose key it holds). again is
// the advice for a rename that fails after the service accepted: the
// command that issues the key once more.
func withNewKey(path, header, again string, send func(digest string) error) error {
	key, err := msgstore.NewKey()
	if err != nil {
		return err
	}
	text := key
	if header != "" {
		text = header + "\n" + key
	}
	tmp, err := msgstore.WriteKeyTemp(path, text)
	if err != nil {
		return fmt.Errorf("the key file cannot be written: %w", err)
	}
	if err := send(msgstore.Digest(key)); err != nil {
		os.Remove(tmp)
		return err
	}
	beforeKeyRename()
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("the service accepted the new key but its file could not be put at %s (%v); the name has no usable key file now: %s", path, err, again)
	}
	return nil
}

// beforeKeyRename runs between the service's acceptance of a new key and
// the rename of its file; a test pauses there to force two commands to
// overlap.
var beforeKeyRename = func() {}

// keyLockBusy runs each time the key file's lock is found held; a test
// waits on it to know a command has reached the lock.
var keyLockBusy = func() {}

// keyLockWait is how long a command waits for another one writing the same
// key file.
var keyLockWait = 30 * time.Second

// keyFilePath is the key file a command writes: the given one, made
// absolute so that a binding names the same file from any directory, or
// the name's default.
func keyFilePath(env namesEnv, keyFile, name string) (string, error) {
	if keyFile == "" {
		return msgstore.DefaultKeyFile(env.root, name), nil
	}
	if filepath.IsAbs(keyFile) {
		return filepath.Clean(keyFile), nil
	}
	return filepath.Abs(filepath.Join(env.dir, keyFile))
}

// lockKeyFile takes the exclusive lock beside a key file and returns its
// release. Register and reissue-key hold it from the existence check to
// the rename, so two of them writing one file run one after the other:
// the file always holds the key whose digest the service accepted last.
func lockKeyFile(path string) (func(), error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("the key file's lock cannot be opened: %w", err)
	}
	deadline := time.Now().Add(keyLockWait)
	for {
		ok, err := filelock.TryLock(f)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("the key file's lock cannot be taken: %w", err)
		}
		if ok {
			return func() { filelock.Unlock(f); f.Close() }, nil
		}
		if time.Now().After(deadline) {
			f.Close()
			return nil, fmt.Errorf("another command is writing the key file %s; run this one again when it has finished", path)
		}
		keyLockBusy()
		time.Sleep(50 * time.Millisecond)
	}
}

func namesList(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("list takes no arguments")
	}
	var out struct {
		Names []msgstore.Name `json:"names"`
	}
	if err := namesDo(env, http.MethodGet, "/v1/names", nil, &out); err != nil {
		return err
	}
	if len(out.Names) == 0 {
		fmt.Fprintln(env.out, "no names are registered; register one with `aimem names register`")
		return nil
	}
	var recs struct {
		Members []msgstore.Member `json:"members"`
	}
	noRecs := namesDo(env, http.MethodGet, "/v1/members", nil, &recs)
	members := map[string]msgstore.Member{}
	for _, m := range recs.Members {
		members[m.Name] = m
	}
	looks := waiterLooks(env.root, out.Names)
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ADDRESS\tSTATE\tCLIENT\tKEY\tCLAIMED\tWAITER\tPROJECT\tMEMBER ROLE\tLEAD\tDESCRIPTION")
	for _, n := range out.Names {
		m, lead := members[n.Name], ""
		if m.Lead != "" {
			lead = msgstore.Address(m.Lead)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", n.Address, n.State, n.Client, keyState(n), claimState(n), looks[n.Name].column(),
			cmp.Or(m.Project, "-"), cmp.Or(m.Role, "-"), cmp.Or(lead, "-"), n.Role)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	if noRecs != nil {
		fmt.Fprintf(env.out, "\nThe member records could not be read, so PROJECT, MEMBER ROLE and LEAD are not known: %v\n", noRecs)
	}
	if free := unheld(out.Names); len(free) > 0 {
		_, err := fmt.Fprintf(env.out, "\nNo session holds %s. A session takes its name at its start: start it in the name's checkout. When it is open, give it a prompt, and restart it if that changes nothing.\n", strings.Join(free, ", "))
		return err
	}
	return nil
}

// unheld are the addresses a session could take now and none holds: a
// disabled name or one without a key needs another command first.
func unheld(names []msgstore.Name) []string {
	var out []string
	for _, n := range names {
		if n.State == "active" && n.HasKey && n.Holder == "" {
			out = append(out, n.Address)
		}
	}
	return out
}

func keyState(n msgstore.Name) string {
	if !n.HasKey {
		return "revoked"
	}
	return fmt.Sprintf("gen %d", n.KeyGeneration)
}

func claimState(n msgstore.Name) string {
	if n.Holder == "" {
		return "no"
	}
	return "since " + n.ClaimedAt
}

func namesShow(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	name, err := oneName(pos, false)
	if err != nil {
		return err
	}
	var n msgstore.Name
	if err := namesDo(env, http.MethodGet, namePath(name, ""), nil, &n); err != nil {
		return err
	}
	var ev struct {
		Events []msgstore.Event `json:"events"`
	}
	if err := namesDo(env, http.MethodGet, namePath(name, "/events"), nil, &ev); err != nil {
		return err
	}
	printName(env.out, n)
	fmt.Fprintln(env.out, "history:")
	for _, e := range ev.Events {
		line := fmt.Sprintf("  %s  %-13s by %s", e.At, e.Action, e.Actor)
		if e.Detail != "" {
			line += ": " + e.Detail
		}
		fmt.Fprintln(env.out, line)
	}
	return nil
}

func printName(w io.Writer, n msgstore.Name) {
	fmt.Fprintf(w, "address:  %s\nstate:    %s\nclient:   %s\nrole:     %s\nowner:    %s\nhost:     %s\n", n.Address, n.State, n.Client, n.Role, n.Owner, n.Host)
	if n.Checkout != "" {
		fmt.Fprintf(w, "checkout: %s\n", n.Checkout)
	}
	fmt.Fprintf(w, "key:      %s\n", keyState(n))
	switch {
	case n.Holder != "":
		fmt.Fprintf(w, "claim:    session %s, claim %d, since %s\n", n.Holder, n.Claim, n.ClaimedAt)
		// The process a later claim looks at to see whether this holder's
		// client is gone; with none, only a take-over replaces the holder.
		proc := n.HolderProcess
		if proc == "" {
			proc = "none recorded: only --take-over replaces this holder"
		}
		fmt.Fprintf(w, "process:  %s\n", proc)
	case n.ReleasedBy != "":
		fmt.Fprintf(w, "claim:    none; released at %s by the end of session %s, which takes it back as claim %d\n", n.ReleasedAt, n.ReleasedBy, n.Claim)
	default:
		fmt.Fprintln(w, "claim:    none")
	}
}

func namesState(cmd string, args []string, env namesEnv) error {
	fs := flag.NewFlagSet(cmd, flag.ContinueOnError)
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	name, err := oneName(pos, false)
	if err != nil {
		return err
	}
	state := map[string]string{"disable": "disabled", "enable": "active"}[cmd]
	var n msgstore.Name
	if err := namesDo(env, http.MethodPut, namePath(name, "/state"), map[string]string{"state": state}, &n); err != nil {
		return err
	}
	if state == "disabled" {
		fmt.Fprintf(env.out, "%s is disabled; its claim ended and its history stays\n", n.Address)
	} else {
		fmt.Fprintf(env.out, "%s is active; a session claims it anew\n", n.Address)
	}
	return nil
}

func namesReissue(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("reissue-key", flag.ContinueOnError)
	keyFile := fs.String("key-file", "", "where to write the new key")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	name, err := oneName(pos, false)
	if err != nil {
		return err
	}
	path, err := keyFilePath(env, *keyFile, name)
	if err != nil {
		return err
	}
	// A checkout bound to the name with a key file of its own claims with
	// that file, so a plain reissue run there writes it. The binding is
	// found as a claim finds it: the nearest one up to the checkout's top.
	bound := false
	var b *msgstore.Binding
	if *keyFile == "" {
		b, err = msgstore.FindBinding(env.root, env.dir)
		if err != nil {
			return errors.New("this checkout's name binding cannot be read, so the key file a plain reissue should write is not known; nothing was changed: give the key file with --key-file")
		}
		if b != nil && b.Name == name && b.KeyFile != "" && !samePath(b.KeyFile, path) {
			path, bound = b.KeyFile, true
		}
	}
	if err := notAnotherDefault(env, name, path); err != nil {
		return err
	}
	unlock, err := lockKeyFile(path)
	if err != nil {
		return err
	}
	defer unlock()
	// Under the lock no other aimem command writes the file, so what it
	// holds now is what the service checks and what the rename replaces.
	replaces, err := destination(path)
	if err != nil {
		return err
	}
	var n msgstore.Name
	if err := withNewKey(path, "", "run reissue-key again", func(digest string) error {
		err := namesDo(env, http.MethodPut, namePath(name, "/key"), map[string]any{"key_digest": digest, "replaces": replaces}, &n)
		if err != nil && strings.Contains(err.Error(), `unknown field "replaces"`) {
			return errors.New("the local service is older than this aimem and cannot check whose key the file holds, so nothing was changed: restart the service with this version, then run this again")
		}
		return err
	}); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "issued a new key for %s (generation %d)\nkey file: %s\n", n.Address, n.KeyGeneration, path)
	if bound {
		fmt.Fprintf(env.out, "This checkout is bound to %s with that key file, so the reissue wrote it.\n", n.Address)
		if line := boundAbove(env, b.Checkout); line != "" {
			fmt.Fprintln(env.out, line)
		}
		if def := msgstore.DefaultKeyFile(env.root, name); fileExists(def) {
			fmt.Fprintf(env.out, "The default key file %s was left as it is; this checkout claims with the binding's file.\n", def)
		}
	}
	fmt.Fprintf(env.out, "The old key no longer works and the name's claim ended; the session claims it again.\n")
	return nil
}

func fileExists(path string) bool { _, err := os.Lstat(path); return err == nil }

// notAnotherDefault refuses a key file that is another name's default key
// file, whether that name is registered or not: the default path belongs
// to its name. It also refuses a key file where aimem writes or removes
// files without reading them: the checkouts' bindings and the messages
// database's directory.
func notAnotherDefault(env namesEnv, name, path string) error {
	root, err := filepath.Abs(env.root)
	if err != nil {
		return err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	for _, d := range []string{filepath.Join(msgstore.KeysDir(root), "bindings"), hubKeysDir(root), msgstore.Dir(root)} {
		if inside(d, path) {
			return fmt.Errorf("%s is inside %s, where aimem keeps files of its own; give %s a key file elsewhere", path, d, msgstore.Address(name))
		}
	}
	dir, base := filepath.Split(path)
	if tempName(base) {
		return fmt.Errorf("%s has the form of aimem's own temp files (NAME.DIGITS.tmp), which a key command writes and renames; give %s a key file with another name", path, msgstore.Address(name))
	}
	if !samePath(dir, msgstore.KeysDir(root)) || !strings.HasSuffix(strings.ToLower(base), ".key") {
		return nil
	}
	stem := base[:len(base)-len(".key")]
	if runtime.GOOS == "windows" {
		stem = strings.ToLower(stem)
	}
	if msgstore.ValidName(stem) != nil || stem == name {
		return nil
	}
	return fmt.Errorf("%s is the default key file of the name %s; give %s a key file of its own", path, stem, msgstore.Address(name))
}

// tempName reports whether base has the form of the temp files the key
// and binding writers make: anything, a dot, digits, ".tmp".
func tempName(base string) bool {
	rest, ok := strings.CutSuffix(strings.ToLower(base), ".tmp")
	if !ok {
		return false
	}
	i := strings.LastIndexByte(rest, '.')
	digits := rest[i+1:]
	if i < 0 || digits == "" {
		return false
	}
	return strings.Trim(digits, "0123456789") == ""
}

// inside reports whether path is dir or below it, as the filesystem
// compares names.
func inside(dir, path string) bool {
	if runtime.GOOS == "windows" {
		dir, path = strings.ToLower(dir), strings.ToLower(path)
	}
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// samePath compares two paths as the filesystem does: cleaned, and
// without regard to case on Windows.
func samePath(a, b string) bool {
	if aa, err := filepath.Abs(a); err == nil {
		a = aa
	}
	if bb, err := filepath.Abs(b); err == nil {
		b = bb
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// destination is what a reissue's destination holds now, as the service
// checks it: "" for no file, else the digest of the name key it holds.
// Anything else at the path is refused before a new key is made, since
// replacing it could lose a file that is not aimem's: a symbolic link, a
// directory, a file other accounts can read or that cannot be read, or a
// file that holds no name key.
func destination(path string) (string, error) {
	if exists, err := regularOrAbsent(path); err != nil || !exists {
		return "", err
	}
	key, err := msgstore.ReadKey(path)
	if err != nil {
		return "", fmt.Errorf("%v; nothing was changed: whose key it holds cannot be told, so remove the file or give another --key-file", err)
	}
	if !msgstore.ValidKey(key) {
		return "", fmt.Errorf("the file %s holds no name key; nothing was changed: remove it, or give another --key-file", path)
	}
	return msgstore.Digest(key), nil
}

// regularOrAbsent reports whether a key command may look into path: false
// with no error when nothing is there, true for a regular file, and an
// error, with nothing changed, for a link, a directory or anything else.
func regularOrAbsent(path string) (bool, error) {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("the key file %s cannot be looked at (%v); nothing was changed", path, err)
	}
	switch {
	case fi.Mode()&os.ModeSymlink != 0:
		return false, fmt.Errorf("%s is a symbolic link; nothing was changed: give the file it points to with --key-file, or remove the link", path)
	case fi.IsDir():
		return false, fmt.Errorf("%s is a directory; nothing was changed: give another --key-file", path)
	case !fi.Mode().IsRegular():
		return false, fmt.Errorf("%s is not a regular file; nothing was changed: give another --key-file", path)
	}
	return true, nil
}

func namesRevoke(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("revoke-key", flag.ContinueOnError)
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	name, err := oneName(pos, false)
	if err != nil {
		return err
	}
	var n msgstore.Name
	if err := namesDo(env, http.MethodDelete, namePath(name, "/key"), nil, &n); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "revoked the key of %s; its claim ended, and nobody can claim it until `aimem names reissue-key %s`\n", n.Address, n.Name)
	return nil
}

func namesBind(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("bind", flag.ContinueOnError)
	keyFile := fs.String("key-file", "", "the name's key file (default: <state root>/names/NAME.key)")
	dir := fs.String("dir", "", "the checkout (default: the current directory)")
	hub := fs.String("hub", "", "the configured hub of a hub name (default: the default hub)")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	d := env.dir
	if *dir != "" {
		d = *dir
	}
	if len(pos) == 1 && strings.HasPrefix(pos[0], "hub:") {
		return namesBindHub(env, pos[0], *hub, *keyFile, d)
	}
	if *hub != "" {
		return errors.New("--hub goes with a hub name: bind hub:NAME --hub HUB")
	}
	name, err := oneName(pos, false)
	if err != nil {
		return err
	}
	kf := *keyFile
	if kf != "" {
		if kf, err = keyFilePath(namesEnv{root: env.root, dir: env.dir}, kf, name); err != nil {
			return err
		}
		if err := notAnotherDefault(env, name, kf); err != nil {
			return err
		}
	}
	above, _ := msgstore.FindBinding(env.root, d)
	b, path, err := msgstore.SaveBinding(env.root, d, name, kf)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.out, "bound %s to %s\nbinding: %s\n$%s, where set, overrides it for one session.\n", b.Checkout, msgstore.Address(name), path, msgstore.NameEnv)
	if above != nil && above.Checkout != b.Checkout {
		fmt.Fprintf(env.out, "The binding of %s (%s) still holds above this directory; this directory and those below it now take this one.\n", above.Checkout, msgstore.Address(above.Name))
	}
	for _, line := range memberBindNotes(env, b) {
		fmt.Fprintln(env.out, line)
	}
	return nil
}

func namesUnbind(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("unbind", flag.ContinueOnError)
	dir := fs.String("dir", "", "the checkout (default: the current directory)")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	d := env.dir
	if *dir != "" {
		d = *dir
	}
	if len(pos) == 1 && strings.HasPrefix(pos[0], "hub:") {
		return namesUnbindHub(env, pos[0], d)
	}
	if len(pos) != 0 {
		return errors.New("unbind takes no NAME, except hub:NAME for a hub name's binding")
	}
	c, err := msgstore.Canonical(d)
	if err != nil {
		return err
	}
	had := fileExists(msgstore.BindingPath(env.root, c))
	path, err := msgstore.RemoveBinding(env.root, d)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.out, "this checkout has no name binding now (%s)\n", path)
	// Every other names command finds the nearest binding up to the
	// checkout's top, so say where the name still comes from.
	if b, err := msgstore.FindBinding(env.root, d); err == nil && b != nil {
		if had {
			fmt.Fprintf(env.out, "Its name is now %s, from the binding of %s.\n", msgstore.Address(b.Name), b.Checkout)
		} else {
			fmt.Fprintf(env.out, "This directory had no binding of its own, so nothing was changed: its name %s comes from the binding of %s.\n", msgstore.Address(b.Name), b.Checkout)
		}
	}
	// A hub binding is not touched by this form. The advice names the
	// directory that holds it and a command without a path, so it is right
	// from any directory the caller is in.
	if hb, err := msgstore.FindHubBinding(env.root, d); err == nil && hb != nil {
		addr := msgstore.HubReg.Name(hb.Name)
		fmt.Fprintf(env.out, "It is still bound to the hub name %s (the binding of %s); run in that directory, `aimem names unbind %s` removes that binding.\n", addr, hb.Checkout, addr)
	}
	return nil
}

func namesClaim(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("claim", flag.ContinueOnError)
	keyFile := fs.String("key-file", "", "the name's key file")
	session := fs.String("session", "", "the client's session id (the hook passes it)")
	takeOver := fs.Bool("take-over", false, "take the name over from the session that holds it")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	name, err := oneName(pos, true)
	if err != nil {
		return err
	}
	if *session == "" {
		return errors.New("claim needs --session: the client's session id, which the session-start hook passes")
	}
	id, err := msgstore.Resolve(env.root, env.dir, name, *keyFile, env.getenv)
	if err != nil {
		return err
	}
	key, err := msgstore.ReadKey(id.KeyFile)
	if err != nil {
		return err
	}
	var n msgstore.Name
	if err := namesDo(env, http.MethodPost, namePath(id.Name, "/claim"), map[string]any{
		"key": key, "session": *session, "take_over": *takeOver,
	}, &n); err != nil {
		return withBoundAbove(env, id.BoundAt, err)
	}
	fmt.Fprintf(env.out, "session %s holds %s (claim %d; the name came from the %s)\n", n.Holder, n.Address, n.Claim, sourceWords(id.Source))
	if line := boundAbove(env, id.BoundAt); line != "" {
		fmt.Fprintln(env.out, line)
	}
	return nil
}

func sourceWords(src string) string {
	switch src {
	case msgstore.NameEnv:
		return "variable " + msgstore.NameEnv
	case "binding":
		return "checkout's binding"
	}
	return "command line"
}

func namesStatus(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	session := fs.String("session", "", "the client's session id (default: the one the name's client gives its processes)")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	name, err := oneName(pos, true)
	if err != nil {
		return err
	}
	id, err := msgstore.Resolve(env.root, env.dir, name, "", env.getenv)
	if err != nil {
		return err
	}
	sid := *session
	if sid == "" {
		var n msgstore.Name
		if err := namesDo(env, http.MethodGet, namePath(id.Name, ""), nil, &n); err != nil {
			return err
		}
		sid = msgstore.Session(n.Client, env.getenv, nil)
	}
	var h struct {
		Address string `json:"address"`
		Holds   bool   `json:"holds"`
		Reason  string `json:"reason"`
	}
	if err := namesDo(env, http.MethodGet, namePath(id.Name, "/holder")+"?session="+url.QueryEscape(sid), nil, &h); err != nil {
		return err
	}
	if !h.Holds {
		// A person who reads the list in a plain terminal is sent here for
		// the reason, so the holder's view comes before the refusal.
		var n msgstore.Name
		if namesDo(env, http.MethodGet, namePath(id.Name, ""), nil, &n) == nil && n.Holder != "" {
			printWaiterView(env, id.Name, n.Holder)
		}
		return withBoundAbove(env, id.BoundAt, fmt.Errorf("this session does not hold %s: %s", h.Address, h.Reason))
	}
	fmt.Fprintf(env.out, "this session (%s) holds %s\n", sid, h.Address)
	printWaiterView(env, id.Name, sid)
	if line := boundAbove(env, id.BoundAt); line != "" {
		fmt.Fprintln(env.out, line)
	}
	return nil
}

// printWaiterView writes the local view of a held name: its holder's waiter
// and the Codex homes.
func printWaiterView(env namesEnv, name, holder string) {
	printWaiter(env.out, holderWaiter(env.root, holder, name))
	printCodexStatus(env.out, env.root)
}

// boundAbove is the line that names the directory a binding was found in,
// when it is not the one the command ran in; "" otherwise.
func boundAbove(env namesEnv, boundAt string) string {
	if boundAt == "" {
		return ""
	}
	if c, err := msgstore.Canonical(env.dir); err == nil && c == boundAt {
		return ""
	}
	return "The name binding is that of " + boundAt + ", above this directory."
}

// withBoundAbove adds boundAbove's line to a refusal, on a line of its
// own after the reason, so it is printed with the error.
func withBoundAbove(env namesEnv, boundAt string, err error) error {
	if line := boundAbove(env, boundAt); line != "" {
		return fmt.Errorf("%w\n%s", err, line)
	}
	return err
}
