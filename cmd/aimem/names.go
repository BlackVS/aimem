package main

// aimem names: the operator's commands for the local registry of names
// (docs/DESIGN-agent-messaging.md, section 4.1; docs/MESSAGES.md). They speak
// to the local service over its socket. A key is made and written here and
// only its digest is sent at registration; the key itself is sent only to
// claim the name. No command prints a key.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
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
  enable NAME             accept the name again; a session claims it anew
  reissue-key NAME [--key-file PATH]
                          replace the key; the old key stops working and the
                          claim ends
  revoke-key NAME         remove the key; nobody can claim the name until a
                          new key is issued
  bind NAME [--key-file PATH] [--dir DIR]
                          make NAME this checkout's default name; the binding
                          lives under the state root, never in the checkout
  unbind [--dir DIR]      remove this checkout's binding
  claim [NAME] --session ID [--key-file PATH] [--take-over]
                          claim the name for the client session ID; the name
                          is NAME, else $AIMEM_NAME, else the checkout's
                          binding. Claude Code's delivery hook runs this
                          at a session's start, never with --take-over
  status [NAME] [--session ID]
                          whether this session holds the name, and if not,
                          why; the session id is --session, else the one the
                          name's client gives its processes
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
	unlock, err := lockKeyFile(path)
	if err != nil {
		return err
	}
	defer unlock()
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("the key file %s already exists; give another --key-file, or remove it first", path)
	}
	var n msgstore.Name
	if err := withNewKey(path, func(digest string) error {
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
// while a reissue is refused.
func withNewKey(path string, send func(digest string) error) error {
	key, err := msgstore.NewKey()
	if err != nil {
		return err
	}
	tmp, err := msgstore.WriteKeyTemp(path, key)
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
		return fmt.Errorf("the service accepted the new key but its file could not be put at %s (%v); the name has no usable key file now: run reissue-key again", path, err)
	}
	return nil
}

// beforeKeyRename runs between the service's acceptance of a new key and
// the rename of its file; a test pauses there to force two commands to
// overlap.
var beforeKeyRename = func() {}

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
	tw := tabwriter.NewWriter(env.out, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ADDRESS\tSTATE\tCLIENT\tKEY\tCLAIMED\tROLE")
	for _, n := range out.Names {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n", n.Address, n.State, n.Client, keyState(n), claimState(n), n.Role)
	}
	return tw.Flush()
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
	if n.Holder != "" {
		fmt.Fprintf(w, "claim:    session %s, claim %d, since %s\n", n.Holder, n.Claim, n.ClaimedAt)
	} else {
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
	unlock, err := lockKeyFile(path)
	if err != nil {
		return err
	}
	defer unlock()
	var n msgstore.Name
	if err := withNewKey(path, func(digest string) error {
		return namesDo(env, http.MethodPut, namePath(name, "/key"), map[string]string{"key_digest": digest}, &n)
	}); err != nil {
		return err
	}
	fmt.Fprintf(env.out, "issued a new key for %s (generation %d)\nkey file: %s\nThe old key no longer works and the name's claim ended; the session claims it again.\n", n.Address, n.KeyGeneration, path)
	return nil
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
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	name, err := oneName(pos, false)
	if err != nil {
		return err
	}
	d := env.dir
	if *dir != "" {
		d = *dir
	}
	kf := *keyFile
	if kf != "" {
		if kf, err = keyFilePath(namesEnv{root: env.root, dir: env.dir}, kf, name); err != nil {
			return err
		}
	}
	b, path, err := msgstore.SaveBinding(env.root, d, name, kf)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.out, "bound %s to %s\nbinding: %s\n$%s, where set, overrides it for one session.\n", b.Checkout, msgstore.Address(name), path, msgstore.NameEnv)
	return nil
}

func namesUnbind(args []string, env namesEnv) error {
	fs := flag.NewFlagSet("unbind", flag.ContinueOnError)
	dir := fs.String("dir", "", "the checkout (default: the current directory)")
	pos, err := parseNames(fs, args)
	if err != nil {
		return err
	}
	if len(pos) != 0 {
		return errors.New("unbind takes no NAME")
	}
	d := env.dir
	if *dir != "" {
		d = *dir
	}
	path, err := msgstore.RemoveBinding(env.root, d)
	if err != nil {
		return err
	}
	fmt.Fprintf(env.out, "this checkout has no name binding now (%s)\n", path)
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
		return err
	}
	fmt.Fprintf(env.out, "session %s holds %s (claim %d; the name came from the %s)\n", n.Holder, n.Address, n.Claim, sourceWords(id.Source))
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
		return fmt.Errorf("this session does not hold %s: %s", h.Address, h.Reason)
	}
	fmt.Fprintf(env.out, "this session (%s) holds %s\n", sid, h.Address)
	return nil
}
