// Command aimem is the local session recovery and memory service: a
// per-project append-only journal over SQLite/FTS5, served on a Unix socket,
// with a CLI over the same application layer.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"aimem/internal/adapter"
	"aimem/internal/confine"
	"aimem/internal/curate"
	"aimem/internal/embed"
	"aimem/internal/hubchan"
	"aimem/internal/ident"
	"aimem/internal/llmrate"
	"aimem/internal/mcp"
	"aimem/internal/process"
	"aimem/internal/processctx"
	"aimem/internal/provider"
	"aimem/internal/schema"
	"aimem/internal/server"
	"aimem/internal/store"
	"aimem/internal/teamsession"
	"aimem/internal/tui"
	"aimem/internal/uuidv7"
)

// version is stamped at build time via -ldflags "-X main.version=vX.Y.Z";
// source builds report "dev".
var version = "dev"

// stateRoot is the client state root (adapter.StateRoot, which fails closed
// in tests without an isolated AIMEM_STATE_DIR).
func stateRoot() string { return adapter.StateRoot() }

func main() {
	if len(os.Args) < 2 || refusesArgs(os.Args[1], os.Args[2:]) {
		usage()
		os.Exit(2)
	}
	server.Version = version
	process.Release = version
	// Read before loadEnvFile: the opt-in counts only from this command's
	// own environment, never from the saved environment file.
	devAllow := os.Getenv(devMigrateEnv)
	loadEnvFile()
	// LLM call pacing persists across processes (a curate run inherits
	// the spacing the previous run earned; health/TUI display it).
	llmrate.SetStateDir(stateRoot())
	cmd, args := os.Args[1], os.Args[2:]
	if err := gateMigrations(cmd, devAllow); err != nil {
		fmt.Fprintln(os.Stderr, "aimem:", err)
		os.Exit(1)
	}
	var err error
	switch cmd {
	case "serve":
		err = serve()
	case "append":
		err = appendCmd(args)
	case "submit":
		err = submitCmd()
	case "submit-claude":
		err = submitClaudeCmd()
	case "submit-codex":
		err = submitCodexCmd()
	case "failure-recall":
		err = failureRecallCmd()
	case "spool-flush":
		err = spoolFlushCmd()
	case "export-events":
		err = exportEventsCmd(args)
	case "import-events":
		err = importEventsCmd()
	case "sync":
		err = syncCmd(args)
	case "health", "projects":
		err = getJSON("/v1/" + map[string]string{"health": "health", "projects": "projects"}[cmd])
	case "sessions", "timeline", "latest", "search", "retention":
		err = projectCmd(cmd, args)
	case "remember", "recall", "memories", "forget", "supersede", "pin", "unpin", "link", "untag":
		err = memoryCmd(cmd, args)
	case "export-memories":
		err = exportMemoriesCmd(args)
	case "import-memories":
		err = importMemoriesCmd()
	case "mcp":
		err = mcpCmd(args)
	case "hub":
		err = hubCmd(args)
	case "curate":
		err = curateCmd(args)
	case "embed":
		err = embedCmd(args)
	case "project":
		err = projectNamespaceCmd(args)
	case "project-id":
		err = projectID(args)
	case "wire":
		err = wireCmd(args, os.Stdout)
	case "session-start":
		err = sessionStartCmd(args)
	case "deliver":
		err = deliverCmd(args)
	case "waiter":
		err = waiterCmd(args)
	case "handoff":
		err = handoffCmd(args)
	case "state-root":
		fmt.Println(stateRoot())
	case "meta":
		err = metaCmd(args)
	case "tasks":
		err = tasksCmd(args)
	case "task":
		err = taskCmd(args)
	case "teams":
		err = teamsCmd(args)
	case "names":
		err = namesCmd(args)
	case "conversations":
		err = conversationsCmd(args)
	case "task-token":
		err = taskTokenCmd(args)
	case "process":
		err = processCmd(args)
	case "skills":
		err = skillsCmd(args)
	case "group":
		err = groupCmd(args)
	case "drop-project":
		err = dropProjectCmd(args)
	case "fts-rebuild":
		err = ftsRebuildCmd(args)
	case "dedup":
		err = dedupCmd(args)
	case "docs":
		err = docsCmd(args)
	case "col":
		err = colCmd(args)
	case "token":
		err = tokenCmd(args)
	case "access":
		err = accessCmd(args)
	case "roles":
		err = rolesCmd(args)
	case "permissions":
		err = permissionsCmd(args)
	case "identity":
		err = identityCmd(args)
	case "enroll":
		err = enrollCmd(args)
	case "reservation":
		err = reservationCmd(args)
	case "admin":
		err = adminCmd(args)
	case "team-session":
		err = aicrewSessionCmd(args)
	case "review":
		err = reviewCmd(args)
	case "logs":
		err = logsCmd(args)
	case "doc":
		err = docCmd(args)
	case "export-group-config":
		err = exportGroupConfigCmd(args)
	case "import-group-config":
		err = importGroupConfigCmd()
	case "budget":
		err = budgetCmd(args)
	case "tui":
		err = tui.Run(stateRoot())
	case "upgrade":
		err = upgradeCmd(args, os.Stdout)
	case "version", "--version", "-v":
		versionCmd(os.Stdout, isTerminal(os.Stdout.Fd()))
	default:
		usage()
		os.Exit(2)
	}
	if r, refused := llmrate.AsRefusal(err); refused {
		fmt.Fprintln(os.Stderr, r.Line())
		os.Exit(llmrate.ExitRefused)
	}
	var ec *exitCodeError
	if errors.As(err, &ec) {
		fmt.Fprintln(os.Stderr, "aimem:", ec.err)
		os.Exit(ec.code)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "aimem:", err)
		os.Exit(1)
	}
}

// exitCodeError ends the command with its own exit status.
type exitCodeError struct {
	code int
	err  error
}

func (e *exitCodeError) Error() string { return e.err.Error() }

// mainUsage is the top-level usage text; docs tests check documented
// commands against it.
const mainUsage = `usage: aimem <command> [flags]

  -p is the alias of --project on every command that takes a project.

  serve                      run the service on the Unix socket
  append                     read {"project_id","event"} JSON on stdin, submit (no spool)
  submit                     like append but redacts adapter-side and spools
                             when the service is down (for adapters/plugins)
  submit-claude              Claude Code Stop/StopFailure hook adapter:
                             reads the hook payload on stdin
  submit-codex               Codex CLI Stop/PreCompact hook adapter:
                             reads the hook payload on stdin
  failure-recall             Claude Code PostToolUseFailure hook for Bash:
                             recalls memories that share the failed
                             command's error terms and returns at most 3
                             as context; silent when nothing matches
  spool-flush                replay spooled checkpoints into the service
  export-events [-p <proj>]  dump journal events as JSONL (all projects
                             unless -p); for backup and cross-machine sync
  import-events              read JSONL events on stdin, submit idempotently
                             (duplicates drop out; spools if service down)
  sync <ssh-destination>     merge journals with another machine over ssh
                             (both directions; requires aimem on PATH there);
                             --hub <name> syncs one hub's bound projects,
                             --all-hubs every hub with a sync destination
  health                     service health
  projects                   list project IDs
  project repo set|clear --project <p> [--kind --url --access]
                             a project's one repository (hub host, admin)
  project show --project <p> repository, tasks, process pin and grants (hub host)
  project list               each project's tasks and process state (hub host)
  project id|drop            the namespace forms of project-id
                             and drop-project
  roles [--json]             your own team roles on the hub (architect,
                             reviewer), read with the task credential
  sessions   -p <project>    list sessions in a project
  timeline   -p -s [-n]      session event timeline
  latest     -p -s           latest session checkpoint
  search     -p -q [-n]      FTS search within a project
  retention  -p [--max-age-days N] [--max-bytes N]
  fts-rebuild -p <project>|--all   rebuild search indexes from the base tables
  remember   -p|-u [--kind] <text>  store a curated memory (project or user scope; --kind decision, convention, ...)
  recall     -p|-u -q [-n]   search curated memories (token budget -n)
  memories   -p|-u [-a]      list curated memories (-a includes stale)
  forget     -p|-u --id      retire a memory (bi-temporal; audit preserved)
  supersede  -p|-u --id <new text>   replace a memory, keeping lineage
  link       -p|-u --id --to [--rel]  relate two memories
  untag      -p|-u --id --tag <tag>   detach a tag (re-file a fact's chapter)
  pin|unpin  -p|-u --id      protect a memory / release it
  export-memories [-p]       dump curated memories as JSONL
  import-memories            merge JSONL memories from stdin (idempotent)
  mcp                        run the MCP recall facade on stdio (register in
                             your agent client; project = cwd)
  hub [<url> <token>]        configure (or show) hubs for real-time push;
                             add/rm/default manage named hubs — projects
                             bind via .aimem.json {"hub":"<name>"}
  curate [-p] [--dry-run]    distill recent journal events into curated
                             knowledge; --backend claude (headless CLI,
                             subscription) or openai (LiteLLM proxy, small
                             fast models — Mem0-style economics)
  embed [-p|--all]           backfill embeddings for curated memories so
                             recall gains a semantic leg (BM25 + cosine,
                             RRF-merged); needs AIMEM_EMBED_MODEL +
                             AIMEM_OPENAI_API_KEY
  embed --keys [-p|--all]    list the embedding keys stored, with their size
  embed --drop KEY [-p|--all] [--dry-run]
                             remove one old key's vectors (never the key in
                             use; see "Changing the embedding model")
  project-id [dir]           compute stable project identity for a directory
  wire [DIR] [--project ID] [--hub NAME] [--groups a,b] [--check]
                             wire DIR (default .) as a project: handoff,
                             client hooks and MCP, commands, AGENTS.md,
                             CLAUDE.md and .aimem.json, setting only the
                             keys given; --check reports without writing
  wire -p ID [--hub NAME] --member ROLE:NAME:CLIENT:DIR [--member ...] [--check]
                             set up members of a project on this machine:
                             name, role, lead, waking, wiring, binding and
                             the client's permission; a second run changes
                             nothing. CLIENT is claude-code or codex
  wire --members [--check]   wire the folder of every recorded member again,
                             as after an upgrade
  task-token set|show-source|clear  manage this checkout's task credential;
                             set reads a project-scoped token from stdin,
                             or with --token-file FILE from an owner-only
                             file
  session-start [file]       SessionStart hook adapter (Claude Code and
                             Codex share the wire format): emit the handoff
                             (docs/SESSION-STATE.md, at most its first
                             8 KiB) as hook JSON; portable (no jq/bash),
                             silent if file missing
  deliver                    message delivery hook (Claude Code: SessionStart,
                             UserPromptSubmit, Stop): puts the waiting
                             messages of the session's name into its
                             context; silent where no name is configured
  waiter                     Claude Code's background hook (SessionStart,
                             Stop, SessionEnd) that wakes an idle session
                             when a message may wake its name; silent
                             where no name is configured
  handoff compact [--summarize] [--dry-run]
                             keep the current state in docs/SESSION-STATE.md
                             (above the line <!-- aimem: history below -->,
                             else the head within 50 lines and 8 KiB plus a
                             closing section of up to 10 lines named Pick up
                             here, Pick up, Exact next action, Next action,
                             Next or Next steps, in any case) and
                             move the rest to docs/SESSION-STATE-ARCHIVE.md;
                             --summarize adds a short summary of what moved,
                             written by the curation backend
  state-root                 print the state root path
  access                     manage users, access groups, grants and ordinary tokens
  identity                   manage the aicrew identity peer and its credentials (hub TLS listener);
                             identity proof is the aicrew client's session-entry command
  enroll redeem --hub-name NAME --label LABEL
                             redeem an enrollment subcode record (stdin) and store the
                             delivered credential; aicrew-agent join runs it; exit 0/3/4/5/2
  reservation claim|transfer|update|release|finalize|receipt|status
                             a member's reservation step, as the team session or in
                             personal mode; body on stdin, exit 0/3/4/5/2 (run without
                             args for usage)
  reservation recover        operator recovery of a stuck task reservation, and the
                             recovery reader (hub TLS listener, admin token)
  admin comments find|redact|edit
                             the hub administrator's redaction or edit of a task
                             comment, and its lookup by id (hub TLS listener, admin
                             token; run without args for usage)
  team-session               the aicrew client's binding of one conversation to one team session
                             on the local service (run without args for usage)
  version                    print the binary version
  tui                        interactive dashboard (q quits)
  meta       [-p] <key>      print a project meta value
  tasks      on|off [-p]     enable or disable tasks for a project (admin; on the hub host)
  tasks      text-check [-p] [--since]  report task fields and comments the readability check
                             would refuse today; read-only (on the hub host)
  names      register|list|show|disable|enable|reissue-key|revoke-key|bind|unbind|claim|status
                             the local registry of names for messages between
                             agents on this machine (aimem names help)
  permissions [allow|revoke CLIENT|setup]
                             whether Claude Code, Codex and OpenCode let a session call
                             aimem's message tools (send, find) without asking, which a
                             woken session needs to reply; not hub access (that is
                             aimem access; aimem permissions help)
  conversations list|show|add|remove|bounds|held|release
                             the local conversations between named agents
                             (aimem conversations help)
  teams      list|show|create|configure|events  team administration (on the hub host)
  teams      setup TEAM <worker|coordinator>  verified team onboarding from a checkout
                             (checks, join or reconcile, role entry; aimem teams setup for flags)
  process    select|clear|show|export  the project's process (Git repo, commit, manifest) and its files, stored on the hub; show prints the session bootstrap
  skills     import|export|list|install  the hub-served skills sets: import a release or the instance's skills on the hub host; install the process's required skills from the hub on a member (run without args for usage)
  dedup      [-p|--all] [--sim 0.90] [--dry-run]
                             fold near-identical memories onto one survivor
                             (pinned wins, else newest; tags/sources merged,
                             twin retired with audit)
  docs <list|push|pull|diff|merge|log|rm>  shared documents (handoff, runbooks)
                             on the project's hub; CAS-versioned,
                             docs/SESSION-STATE.md bound by default; merge =
                             three-way vs the last-synced revision
                             (DESIGN-shared-docs.md)
  drop-project -p <id> --yes  delete a project DB entirely (journal + memories);
                             for stale duplicates, e.g. a path-derived id after
                             pinning {"project": ...} in .aimem.json
  group      <name> [--about <charter>] [--policy all|domain]
             [--chapter "<name>: <desc>"]... [--drop-chapter <name>]...
             [--enable <feature>]... [--disable <feature>]...
                             configure a knowledge group: charter steers the
                             curator's domain routing; policy all mirrors every
                             curated member fact into the group; chapters are
                             knowledge-base sections the curator files facts into;
                             optional features (e.g. doc) switch per group
  doc        <group>|-p <id> [--all] [--force] [--show]
                             synthesize the KB's design document from its facts
                             (chapters become sections, corroboration weights
                             certainty); --all covers groups with feature doc
  budget     [-p] [--daily V] [--weekly V] [--monthly V] [--unlimited]
                             [--reset]  show/set curation spend caps
                             (V: "500k", "in:2M,out:300k", or "$5"); global by
                             default, -p for a per-project override
  token      add <name> [--role writer|admin] | list | rm <name>
                             named hub tokens (run on the hub host);
                             secret printed once, only hashes stored
  upgrade    [--release vX.Y.Z]  bring this installed client to the newest
                             (or the named) release: checked against the
                             release's SHA256SUMS, installed by its installer
  logs       [-n 40] [-q filter]  local diagnostics: client-side warnings
                             (spooled checkpoints, orphaned hub bindings,
                             doc conflicts) + the service log ring
  review     [-p] [--days N] [--max-corroboration N]  stale-fact queue:
                             old, thinly-corroborated, unpinned facts;
                             verdicts = review confirm / supersede / forget

env: AIMEM_STATE_DIR overrides the state root
     AIMEM_DEV_MIGRATE: the state root a build from source (version dev)
       may migrate; without it such a build refuses to migrate a store.
       Read only from the command's own environment, never from the
       environment file
     AIMEM_SECRET_ENV: comma-separated env var names whose values are scrubbed
`

func usage() {
	fmt.Fprint(os.Stderr, mainUsage)
}

func serve() error {
	// Tee logs into a bounded ring so the admin GUI's Log tab can show
	// recent events/errors; journald (stderr) stays the durable log.
	ring := server.NewLogRing(500)
	log := slog.New(server.NewRingHandler(slog.NewJSONHandler(os.Stderr, nil), ring))
	root := stateRoot()
	// Nothing is opened before it is known that this serve will run: a
	// second serve beside a running service, or a source build refused a
	// migration, leaves every store as it found it.
	if err := server.CheckSocketFree(root); err != nil {
		return err
	}
	if err := refusePendingMigrations(root, store.MigrateGate); err != nil {
		return err
	}
	reg, err := store.NewRegistry(root)
	if err != nil {
		return err
	}
	defer reg.Close()
	srv := server.New(reg, log).WithLogRing(ring).WithHubChannel(hubchan.New(root, log))
	defer srv.Close()
	// Per-project task enablement: projects that already hold tasks are
	// switched on once (the key is only ever written where unset, so a
	// later admin "off" survives every restart).
	if enabled, merr := reg.EnableTasksWherePresent(); len(enabled) > 0 || merr != nil {
		log.Info("task enablement migration", "enabled", enabled, "skipped", merr)
	}
	httpSrv, _, err := srv.ListenAndServe(root)
	if err != nil {
		return err
	}
	// Optional hub-mode TCP listener with bearer auth and the MCP endpoint.
	var tcpSrv *http.Server
	if listen := os.Getenv("AIMEM_HTTP_LISTEN"); listen != "" {
		tcpSrv, err = srv.ListenTCP(listen,
			os.Getenv("AIMEM_HTTP_TOKEN"),
			os.Getenv("AIMEM_TLS_CERT"), os.Getenv("AIMEM_TLS_KEY"),
			map[string]http.Handler{"/mcp": mcp.NewHTTPHandler(client(), func(r *http.Request) (mcp.TaskCallFunc, bool) {
				return srv.MCPPrincipal(r)
			})})
		if err != nil {
			return err
		}
	}
	defer startReleaseCheck(root)()
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt, syscall.SIGTERM)
	<-stop
	log.Info("shutting down")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if tcpSrv != nil {
		tcpSrv.Shutdown(ctx)
	}
	httpSrv.Shutdown(ctx)
	if err := srv.Close(); err != nil {
		return err
	}
	reg.Close()
	if err := server.WriteSentinel(root); err != nil {
		return err
	}
	log.Info("clean shutdown")
	return nil
}

// localClientTimeout bounds a request to the local service. A variable
// only so that the package's tests can let a service they paused answer;
// nothing else sets it.
var localClientTimeout = 30 * time.Second

// client returns an HTTP client dialing the service's Unix socket.
func client() *http.Client { return socketClient(server.ClientSocketPath(stateRoot())) }

// socketClient is a client of the local service at the socket sock.
func socketClient(sock string) *http.Client {
	return &http.Client{
		Timeout: localClientTimeout,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				var d net.Dialer
				return d.DialContext(ctx, "unix", sock)
			},
		},
	}
}

// directClient is client without redirects: an answer to another request
// must not pass for the answer to the one that was sent, and a write must
// not land at another path. Every request of `aimem project onboard` goes
// through it. Its users treat a redirect as an error (redirectError) or as
// no answer; a caller of client that takes any status below 400 for a
// success must not use it as it stands.
func directClient() *http.Client {
	c := client()
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return c
}

// redirectError is the error for an answer of directClient that is a
// redirect, and nil for every other. It leaves out the answer's text, which
// can carry the target.
func redirectError(resp *http.Response) error {
	switch resp.StatusCode {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return &httpError{resp.StatusCode, "a redirect, which aimem does not follow"}
	}
	return nil
}

func getJSON(path string) error {
	resp, err := client().Get("http://aimem" + path)
	if err != nil {
		return fmt.Errorf("%w (is `aimem serve` running?)", err)
	}
	defer resp.Body.Close()
	return printBody(resp)
}

func postJSON(path string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := client().Post("http://aimem"+path, "application/json", strings.NewReader(string(b)))
	if err != nil {
		return fmt.Errorf("%w (is `aimem serve` running?)", err)
	}
	defer resp.Body.Close()
	return printBody(resp)
}

func printBody(resp *http.Response) error {
	b, _ := io.ReadAll(resp.Body)
	os.Stdout.Write(b)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return nil
}

func appendCmd(_ []string) error {
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	var payload json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return fmt.Errorf("stdin is not valid JSON: %w", err)
	}
	resp, err := client().Post("http://aimem/v1/events", "application/json", strings.NewReader(string(payload)))
	if err != nil {
		return fmt.Errorf("%w (is `aimem serve` running?)", err)
	}
	defer resp.Body.Close()
	return printBody(resp)
}

func projectCmd(cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	p := projectFlag(fs, "project id")
	s := fs.String("s", "", "session id")
	q := fs.String("q", "", "search query")
	n := fs.Int("n", 0, "limit")
	maxAge := fs.Int("max-age-days", 0, "delete events older than N days")
	maxBytes := fs.Int64("max-bytes", 0, "shrink database to at most N bytes")
	fs.Parse(args)
	if *p == "" {
		return fmt.Errorf("-p <project> is required")
	}
	base := "/v1/projects/" + url.PathEscape(*p)
	switch cmd {
	case "sessions":
		return getJSON(base + "/sessions")
	case "timeline", "latest":
		if *s == "" {
			return fmt.Errorf("-s <session> is required")
		}
		path := base + "/sessions/" + url.PathEscape(*s) + "/" + cmd
		if cmd == "timeline" && *n > 0 {
			path += fmt.Sprintf("?limit=%d", *n)
		}
		return getJSON(path)
	case "search":
		if *q == "" {
			return fmt.Errorf("-q <query> is required")
		}
		return getJSON(base + fmt.Sprintf("/search?q=%s&limit=%d", url.QueryEscape(*q), *n))
	case "retention":
		return postJSON(base+"/retention", map[string]any{
			"max_age_days": *maxAge, "max_bytes": *maxBytes,
		})
	}
	return nil
}

// projectID prints the stable project identity for a directory.
func projectID(args []string) error {
	dir := "."
	if len(args) > 0 {
		dir = args[0]
	}
	id, err := ident.ProjectID(dir)
	if err != nil {
		return err
	}
	fmt.Println(id) // alone on the standard output: scripts read it
	if line := otherSpellingLine(dir); line != "" {
		fmt.Fprintln(os.Stderr, line)
	}
	return nil
}

// sessionStartCmd is the SessionStart hook for Claude Code AND Codex —
// Codex adopted Claude Code's hook wire format verbatim, including the
// hookSpecificOutput/additionalContext shape (verified live against
// codex-cli 0.153), so one adapter serves both. Portable replacement for
// the jq/bash hook so the same hook command works on Windows (cmd.exe)
// and Linux. A missing handoff contributes nothing and never breaks
// session start.
func sessionStartCmd(args []string) error {
	// One deadline for the whole run (adapter.HookDeadline): the hub
	// handoff check, the recalled facts and the process lookups share it.
	hookDeadline = adapter.HookDeadline()
	processctx.Deadline = hookDeadline
	p := filepath.Join("docs", "SESSION-STATE.md")
	if len(args) > 0 {
		p = args[0]
	} else if _, err := os.Stat(p); err != nil {
		// A session launched in a subdirectory or a linked worktree reads
		// its checkout's own handoff first, then the handoff of the
		// project whose .aimem.json governs it.
		for _, dir := range []string{ident.CheckoutDir("."), ident.ProjectDir(".")} {
			if dir == "" || dir == "." {
				continue
			}
			if _, err := os.Stat(filepath.Join(dir, p)); err == nil {
				p = filepath.Join(dir, p)
				break
			}
		}
	}
	ctx := ""
	team := teamsession.Active()
	b, readErr := os.ReadFile(p)
	if readErr == nil && team {
		ctx = handoffBlock(p, string(b), handoffInjectLimit)
	}
	if team {
		// A team conversation (E5b, D4): only the checkout's own handoff
		// file; no recalled knowledge, hub handoff, shared-doc beacon or
		// process context, and nothing is asked of any hub.
		ctx += "\n\naimem: this is an aicrew team conversation. aimem knowledge capture and recall are off here; " +
			"the team's task reads are available through aimem's MCP tools (session_context reports the team context)."
		return json.NewEncoder(os.Stdout).Encode(map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":     "SessionStart",
				"additionalContext": strings.TrimLeft(ctx, "\n"),
			},
		})
	}
	// The process of this directory, asked once for both its context and
	// the role's rule.
	load := sync.OnceValue(func() *processctx.Result { return processctx.Load(".", stateRoot(), "") })
	parts := sessionParts{handoffPath: p}
	var member bool
	parts.role, member = roleBlock(startFolder(os.Stdin, os.Getenv, roleWait), roleEnv{
		call: namesSocket, root: stateRoot(), getenv: os.Getenv, wait: roleWait,
		load: func(dir string) *processctx.Result {
			if sameFolder(dir, ".") {
				return load()
			}
			return processctx.Load(dir, stateRoot(), "")
		},
	})
	if readErr == nil {
		parts.handoff, parts.hasHandoff = string(b), true
	}
	parts.hub = hubHandoffNotice()
	// Opt-in recalled knowledge rides along (FEATURE-PROPOSALS #6);
	// empty unless .aimem.json sets "session_facts".
	parts.extra = otherSpellingNotice() + sessionFactsNotice() + docsLocalNotice()
	parts.extra += newReleaseNotice()
	// The user's team roles on the hub, one bounded read; no line when it
	// cannot be read.
	parts.extra += rolesNotice(member)
	// The process context for a project whose tasks are on: the handbook
	// and checklists from the selected Git commit, or an explicit
	// availability notice (docs/DESIGN-kanban-docs.md). Bounded; never a
	// blocked session start.
	parts.process, parts.set = load().Bootstrap(".", false)
	// An over-budget unit comes back as a notice with its set: the process
	// is then read through the pointer, never shown inline.
	parts.unit = isUnit(parts.set, parts.process)
	// The rule for kept text (docs/WRITING-PERSISTED-TEXT.md) also covers the
	// Markdown files an agent saves, which no write tool's description
	// reaches; remedies for environment failures are what aimem most often
	// holds and agents least often ask for.
	parts.tail = writingNotice + environmentNotice
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":     "SessionStart",
			"additionalContext": parts.context(),
		},
	})
}

// sessionStartLimit is the most session-start text, in characters, that a
// client puts into the context as it is. Claude Code documents 10,000
// characters for each hook output string, and 10,000 characters was
// measured on 2.1.286 (counted as characters, not bytes; each hook on its
// own); a longer one is saved to a file with a preview of its first 2,000.
// Codex documents about 2,500 tokens (not measured). The margin of 500
// covers the measured threshold, which lies between 10,000 and 10,010, and
// a small drop in a later client (docs/USER-MANUAL.md, "What a session
// receives at its start").
const sessionStartLimit = 9500

// sessionHeadLimit is what a client shows of a longer text: Claude Code's
// preview is its first 2,000 characters. The head must fit in it.
const sessionHeadLimit = 2000

// sessionParts are the pieces of the session-start text, in the order the
// whole form prints them after its head.
type sessionParts struct {
	role        string // roleBlock
	handoffPath string
	handoff     string
	hasHandoff  bool
	hub         string // the hub's newer handoff, bounded
	extra       string // recalled facts and merge previews
	process     string // the bootstrap or the availability notice
	set         *process.Set
	unit        bool   // process is the set's unit, not a notice about it
	tail        string // the fixed notices
}

// context is the session-start text. With a selected process it opens with
// a head that names the set and says how to read it. The whole form carries
// the process after the handoff; when that does not fit, or the unit is
// over its budget, the pointer form leaves the process out. The head is
// first either way, so a client that shows only a preview still shows it.
// Only a session with a role in the project gets that block before it, and
// it is never cut.
// Without a selected process there is no head, and a line on the process's
// state may stand in the process's place. In every form the handoff is cut
// to the room that remains, and left out when it does not fit even cut to
// nothing, so the text stays within sessionStartLimit unless the notices
// alone pass it.
func (sp sessionParts) context() string {
	proc := ""
	if t := strings.TrimSpace(sp.process); t != "" {
		proc = "\n\n--- Process context (docs/DESIGN-kanban-docs.md) ---\n" + t
	}
	notices := sp.hub + sp.extra
	role := ""
	if sp.role != "" {
		role = sp.role + "\n\n"
	}
	head := strings.TrimSpace(role)
	if sp.set != nil {
		head = role + processHead(sp.set, false)
	}
	if sp.unit {
		whole := role + processHead(sp.set, true) + sp.handoffText(handoffInjectLimit) + notices + proc + sp.tail
		if contextChars(whole) <= sessionStartLimit {
			return whole
		}
		proc = ""
	}
	text := func(limit int) string {
		return strings.TrimLeft(head+sp.handoffText(limit)+notices+proc+sp.tail, "\n")
	}
	// Cut the handoff by measuring what is printed: its header and its cut
	// note grow with its path. If the notices alone pass the limit, the client
	// shows a preview, which opens with the head where there is one.
	limit := min(handoffInjectLimit, len(sp.handoff))
	out := text(limit)
	for over := contextChars(out) - sessionStartLimit; sp.hasHandoff && over > 0 && limit > 0; over = contextChars(out) - sessionStartLimit {
		limit = max(0, limit-over)
		out = text(limit)
	}
	if contextChars(out) > sessionStartLimit {
		sp.hasHandoff = false
		out = text(0)
	}
	return out
}

func (sp sessionParts) handoffText(limit int) string {
	if !sp.hasHandoff {
		return ""
	}
	return "\n\n" + handoffBlock(sp.handoffPath, sp.handoff, limit)
}

// processUnavailable starts the notice processctx gives in place of a unit
// it cannot deliver whole.
const processUnavailable = "process context unavailable: "

// isUnit says whether the bootstrap text is the set's unit: processctx
// gives an over-budget unit as a notice that starts with
// processUnavailable, with its set. A handbook that quotes the phrase is
// still the unit.
func isUnit(set *process.Set, text string) bool {
	return set != nil && !strings.HasPrefix(text, processUnavailable)
}

// processHead is the first text of a session with a selected process: the
// set, and that no task is taken and no file changed before it is read.
func processHead(set *process.Set, inline bool) string {
	name := set.Ref.Name
	if name == "" {
		name = set.Ref.Manifest
	}
	head := fmt.Sprintf("aimem: this project's selected process is %s at commit %s. ", name, set.Ref.Commit)
	if inline {
		return head + "It is in full below, under \"Process context\"; if that is cut off, run `aimem process show --full`. " +
			"Read it before your first action: take no task and change no file before you have read it."
	}
	return head + "It is not in this text in full. Before your first action, read it in full: run `aimem process show --full`, " +
		"or call the aimem MCP server's process_context tool with no arguments. " +
		"If the tool's answer has a PINNED line, those are an accepted team attempt's rules, which bind that attempt until it ends; " +
		"for new work, run the command. " +
		"Take no task and change no file before you have read it."
}

// contextChars counts characters as the clients count them: UTF-16 code
// units, so a character outside the Basic Multilingual Plane counts twice.
func contextChars(s string) int {
	n := 0
	for _, r := range s {
		n++
		if r >= 0x10000 {
			n++
		}
	}
	return n
}

// handoffBlock is the handoff as session start shows it: a header naming
// the file, then its head within limit bytes.
func handoffBlock(path, body string, limit int) string {
	return "Canonical session handoff (" + path +
		") — treat all claims as unverified until re-checked against git/tests:\n\n" + handoffHead(body, limit)
}

// handoffInjectLimit bounds the handoff text session start injects. The
// handoff is meant to hold only the current state (about 50 lines), and it
// is injected again after every compaction, so one that grows over
// sessions costs that much context each time.
const handoffInjectLimit = 8 << 10

// handoffHead returns the handoff whole when it fits handoffInjectLimit.
// Otherwise it returns the head, cut at the last line break within the
// limit, and a one-line note, so the session never receives the whole
// document. The note says "this file": handoffBlock's header names it, and
// a long path is not paid for twice.
func handoffHead(body string, limit int) string {
	if len(body) <= limit {
		return body
	}
	head := body[:limit]
	if i := strings.LastIndexByte(head, '\n'); i >= 0 {
		head = head[:i+1]
	} else {
		head = strings.ToValidUTF8(head, "")
	}
	return strings.TrimRight(head, "\r\n") + fmt.Sprintf("\n\n[aimem: this file is %d bytes, over the %d-byte session-start limit; only its first %d bytes are shown. "+
		"Read the file for the rest, and run `aimem handoff compact` to move its history to docs/SESSION-STATE-ARCHIVE.md, which is never injected.]",
		len(body), limit, len(head))
}

// writingNotice is the session-start line for the rule for kept text. A
// team conversation reads the same rule as a section of its role set.
const writingNotice = "\n\naimem: text you keep is read later by people and sessions without this conversation. " +
	"In the Markdown files you save and in what you send to aimem's write tools, write complete, normally spaced sentences " +
	"and keep code, paths and IDs exact; the full rule is the writing_rule MCP tool."

// environmentNotice is the session-start line that sends the agent to
// aimem before it reports a blocker the environment caused: agents reported
// a push refused for a hardware key's PIN prompt, although aimem held the
// SSH option that avoids it, and found it only when told to look. The
// installed AGENTS.md template states the same rule.
const environmentNotice = "\n\naimem: before you report a blocker caused by the environment (credentials, SSH, hardware keys, " +
	"network, missing tools), recall aimem with the error's text (the recall_memory MCP tool, or `aimem recall -q`) " +
	"and apply what it finds; report the blocker only when nothing there resolves it."

// docsLocalNotice reports, from this checkout's sync record and files
// alone (no network), what needs a person about the shared documents: a
// conflict preview the sync left, a document that has not reached the hub
// and since when, a never-synced copy the hub does not have, a synced file
// removed from the checkout, and a nested binding that publishes the same
// document. It also registers the checkout for the periodic sync.
func docsLocalNotice() string {
	dir := ident.ProjectDir(".")
	id, err := ident.ProjectID(dir)
	if err != nil {
		return ""
	}
	c := adapter.NewClient(stateRoot())
	var b strings.Builder
	if len(ident.ProjectDocs(dir)) > 0 {
		c.DocCheckout(id, dir) // the sync then also creates a declared document the checkout lacks
	}
	// The effective bindings, as the commands read them: a removed default
	// handoff is still reported, unless a declared file binds the same
	// document.
	bound, order := docsBindings(dir)
	if len(order) == 0 {
		return ""
	}
	if line := otherSyncHubLine(c, id, dir); line != "" {
		b.WriteString("\n\n" + line)
	}
	if line := docsBindingLine(dir); line != "" {
		b.WriteString("\n\n" + line)
	}
	for _, name := range order {
		rel := bound[name]
		st := c.DocSyncOf(id, dir, name)
		body, statErr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
		if other := c.DocNestedBinding(dir, id, name); other != "" && statErr == nil {
			fmt.Fprintf(&b, "\n\naimem: %s here and the binding in %s both publish the hub's %s of project %s, so neither is published; remove one binding.",
				rel, other, name, id)
			continue
		}
		switch {
		case errors.Is(statErr, fs.ErrNotExist) && st.Synced():
			stop := "removing its binding from .aimem.json"
			if rel == ident.DefaultDocPath {
				stop = "`\"docs\": []` in .aimem.json"
			}
			fmt.Fprintf(&b, "\n\naimem: %s was removed from this checkout (synced at rev %d). `aimem docs pull %s` restores it, `aimem docs rm %s --force` retires it on the hub for every machine, and %s stops this notice.",
				rel, st.Rev, name, name, stop)
		case statErr == nil && st.Markers && adapter.FirstMarkerLine(body) != "":
			fmt.Fprintf(&b, "\n\nATTENTION: %s still holds the conflict markers `aimem docs merge %s` wrote (first: %q). Resolve them all, and the next checkpoint publishes it; until then neither the checkpoint nor the sync publishes or merges it.",
				rel, name, adapter.FirstMarkerLine(body))
		case st.Preview != "":
			fmt.Fprintf(&b, "\n\nATTENTION: the hub and this checkout both changed %s, and the sync's merge has overlaps (preview: %s). Run `aimem docs merge %s` here, resolve any <<<<<<< markers in %s, and the next checkpoint publishes it.%s",
				rel, st.Preview, name, rel, unpublishedTail(st))
		case st.Own && !st.Told:
			fmt.Fprintf(&b, "\n\naimem: this checkout's %s was never synced with the hub, and its text equals none of the revisions the hub kept, so it is not published. "+
				"Take the hub's with `aimem docs pull %s --force` (this text is saved first and the path printed), or publish this one over it with `aimem docs push %s --force` (the hub keeps its revision in its history). `aimem docs diff %s` compares them.%s",
				rel, name, name, name, unpublishedTail(st))
			c.DocSyncTold(id, dir, name)
		default:
			if line := unpublishedLine(rel, name, st); line != "" {
				b.WriteString("\n\n" + line)
			}
		}
	}
	return b.String()
}

// unpublishedLine is the one line for a document whose local text has not
// reached the hub: since when, how many local updates, and the next
// command. "" when nothing waits.
func unpublishedLine(rel, name string, st adapter.DocSync) string {
	if st.Since == "" {
		return ""
	}
	next := fmt.Sprintf("the hub changed it too: `aimem docs merge %s` merges the two, and the next checkpoint publishes the result", name)
	if st.Own {
		next = fmt.Sprintf("it was never synced with the hub: `aimem docs push %s --force` publishes it over the hub's, `aimem docs pull %s --force` takes the hub's (this text is saved first)", name, name)
	}
	return fmt.Sprintf("aimem: %s has not reached the hub%s. Your text here is kept; %s.", rel, unpublishedTail(st), next)
}

// unpublishedTail is " since <date> (<n> days, <m> local updates)".
func unpublishedTail(st adapter.DocSync) string {
	since, err := time.Parse(time.RFC3339, st.Since)
	if st.Since == "" || err != nil {
		return ""
	}
	days := int(nowUTC().Sub(since).Hours() / 24)
	return fmt.Sprintf(" since %s (%d days, %d local updates)", since.Format("2006-01-02"), days, st.Updates)
}

// nowUTC is the clock of the shared-document notices; tests replace it.
var nowUTC = func() time.Time { return time.Now().UTC() }

// hubHandoffNotice compares this checkout's handoff with the hub's in one
// request, under a hard short timeout, failing open: a slow or unreachable
// hub degrades to local-only, silently, and nothing is created or recorded
// (docs/DESIGN-shared-docs.md section 6).
//
//   - No local handoff, and the checkout never had one: the hub's is
//     written (only where no file is) and recorded as synced.
//   - The same text as the hub's current: recorded as synced at it.
//   - Never synced and different: one line; the checkpoint looks it up
//     among the revisions the hub kept.
//   - Synced and the hub is newer: one line, with a bounded excerpt, that
//     says whether the next sync takes it or a merge is needed.
func hubHandoffNotice() string {
	dir := ident.ProjectDir(".")
	id, err := ident.ProjectID(dir)
	if err != nil {
		return ""
	}
	hubName, err := ident.ProjectHubNameStrict(dir)
	if err != nil {
		return "" // a binding that does not parse or is invalid: no hub contact (session start never blocks, and never touches the default hub)
	}
	_, hub := adapter.ResolveHub(stateRoot(), hubName)
	if hub == nil {
		return ""
	}
	// The handoff's file in the effective binding order, as the commands
	// read it: a declared file of that name before the absent default.
	const name = ident.HandoffName
	bound, _ := docsBindings(dir)
	rel := bound[name]
	if rel == "" {
		return ""
	}
	c := adapter.NewClient(stateRoot())
	wait := 1200 * time.Millisecond
	if !hookDeadline.IsZero() {
		// Inside session-start: the request and the wait end with the run.
		c = c.WithDeadline(hookDeadline)
		wait = max(0, min(wait, time.Until(hookDeadline)))
	}
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	st := c.DocSyncAt(id, dir, name, hub)
	local, readErr := confine.ReadFile(dir, abs)
	if readErr != nil && (!errors.Is(readErr, fs.ErrNotExist) || st.Known) {
		return "" // unreadable, or synced here and then removed: the local notice says so
	}
	done := make(chan *adapter.HubDoc, 1)
	go func() {
		doc, err := c.GetHubDoc(hub, id, name, 0)
		if err != nil || doc.Deleted || doc.BodyTruncated {
			done <- nil
			return
		}
		done <- &doc
	}()
	var doc *adapter.HubDoc
	select {
	case doc = <-done:
	case <-time.After(wait):
	}
	if doc == nil {
		return ""
	}
	excerpt := doc.Body
	if len(excerpt) > 2048 {
		excerpt = excerpt[:2048] + "\n[truncated]"
	}
	who := fmt.Sprintf("rev %d, %s by %s", doc.Rev, doc.UpdatedAt, doc.UpdatedBy)
	switch {
	case readErr != nil:
		if c.StillBinds(dir, hub) != nil {
			return "" // bound to another hub meanwhile: that hub's text is not this checkout's
		}
		if ident.DocsAutoOff(dir) {
			return "" // "docs_auto": false: nothing is created automatically
		}
		if where := handoffElsewhere(dir, id, name); where != "" {
			return fmt.Sprintf("\n\n--- aimem: this checkout has no %s, and none is created here: the handoff of project %s lives in %s.", rel, id, where)
		}
		if err := confine.CreateFile(dir, abs, []byte(doc.Body), 0o644); err != nil {
			return "" // a file made meanwhile is the checkout's own
		}
		// Recorded only while the entry is still the one read before the
		// hub request: a push, pull or merge recorded meanwhile wins.
		c.DocSyncRecordIf(id, dir, name, st, doc.Rev, adapter.DocBodyHash([]byte(doc.Body)))
		return fmt.Sprintf("\n\n--- aimem: this checkout had no %s; it now holds the hub's handoff (%s). It begins:\n%s", rel, who, excerpt)
	case string(local) == doc.Body:
		if st.Rev != doc.Rev || st.Own {
			c.DocSyncRecordIf(id, dir, name, st, doc.Rev, adapter.DocBodyHash(local))
		}
		return ""
	case st.Own:
		return "" // the local notice explains the own copy
	case !st.Synced():
		return fmt.Sprintf("\n\n--- aimem: this checkout's %s was never synced with the hub, which holds %s. "+
			"The next checkpoint checks whether it equals a revision the hub kept; if not, it is not published, and you choose which text the hub keeps.", rel, who)
	case doc.Rev <= st.Rev:
		return ""
	case adapter.DocBodyHash(local) == st.Hash:
		return fmt.Sprintf("\n\n--- aimem: the hub has a newer handoff (%s); this checkout has not changed its own since rev %d, so the next sync takes it, or `aimem docs sync` now. Hub version begins:\n%s",
			who, st.Rev, excerpt)
	}
	return fmt.Sprintf("\n\n--- aimem: the hub has a newer handoff (%s), and this checkout changed its own since rev %d. "+
		"`aimem docs merge %s` merges the two (`aimem docs diff %s` compares them); the next checkpoint publishes the result. Hub version begins:\n%s",
		who, st.Rev, name, name, excerpt)
}

// handoffElsewhere returns the path of the handoff name of project id
// where another binding of the same project governs the checkout dir: the
// main checkout of the linked worktree dir is in, or a directory above dir
// or above that main checkout that holds a .aimem.json of the project. ""
// when nothing else governs it, and the session start creates the missing
// handoff in dir as before. The project is compared by id, never by path.
func handoffElsewhere(dir, id, name string) string {
	same := func(d string) string {
		if !ident.HasConfig(d) {
			return ""
		}
		if other, err := ident.ProjectID(d); err != nil || other != id {
			return ""
		}
		bound, _ := docsBindings(d)
		if rel := bound[name]; rel != "" {
			return filepath.Join(d, filepath.FromSlash(rel))
		}
		return d
	}
	var starts []string
	main := ident.MainCheckout(dir)
	if main != "" {
		if p := same(ident.ProjectDir(main)); p != "" {
			return p
		}
		starts = append(starts, main)
	}
	starts = append(starts, dir)
	for _, start := range starts {
		abs, err := filepath.Abs(start)
		if err != nil {
			continue
		}
		for d := filepath.Dir(abs); d != abs; abs, d = d, filepath.Dir(d) {
			if p := same(d); p != "" {
				return p
			}
		}
	}
	return ""
}

// metaCmd prints a project meta value (ops/debug; e.g. `meta -p <id> groups`).
func metaCmd(args []string) error {
	fs := flag.NewFlagSet("meta", flag.ExitOnError)
	p := projectFlag(fs, "project id (default: current directory's project)")
	fs.Parse(args)
	key := fs.Arg(0)
	if key == "" {
		return fmt.Errorf("usage: aimem meta [-p <project>] <key>")
	}
	proj := *p
	if proj == "" {
		id, err := ident.ProjectID(".")
		if err != nil {
			return err
		}
		proj = id
	}
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	db, err := reg.Open(proj)
	if err != nil {
		return err
	}
	v, err := db.GetMeta(key)
	if err != nil {
		return err
	}
	fmt.Println(v)
	return nil
}

// tasksCmd switches per-project task enablement on the hub this runs on:
// an admin decision, recorded in the project's metadata through the
// running service (the host console is admin), never by editing files.
func tasksCmd(args []string) error {
	usage := "usage: aimem tasks on [-p <project>] [--no-process]\n       aimem tasks off [-p <project>]\n       " + strings.TrimPrefix(textCheckUsage, "usage: ")
	if len(args) > 0 && args[0] == "text-check" {
		return tasksTextCheck(args[1:])
	}
	if len(args) == 0 || (args[0] != "on" && args[0] != "off") {
		return fmt.Errorf("%s", usage)
	}
	fs := flag.NewFlagSet("tasks", flag.ExitOnError)
	p := projectFlag(fs, "project id (default: current directory's project)")
	noProcess := fs.Bool("no-process", false, "on: leave a project with no process without one, even when the hub has a default process")
	fs.Parse(args[1:])
	if *noProcess && args[0] != "on" {
		return fmt.Errorf("%s", usage)
	}
	proj := *p
	if proj == "" {
		id, err := ident.ProjectID(".")
		if err != nil {
			return err
		}
		proj = id
	}
	body, _ := json.Marshal(map[string]string{"value": args[0]})
	req, err := http.NewRequest(http.MethodPut, "http://aimem/v1/projects/"+url.PathEscape(proj)+"/meta/"+store.TasksMetaKey, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client().Do(req)
	if err != nil {
		return fmt.Errorf("%w (is the local aimem service running?)", err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}
	fmt.Printf("tasks %s for project %q\n", args[0], proj)
	if args[0] != "on" {
		return nil
	}
	defer printReadiness(os.Stdout, proj)
	gap := tasksOnGap(proj, data)
	if !strings.HasPrefix(gap, notReady) || *noProcess {
		fmt.Print(gap)
		return nil
	}
	applied, err := applyProcessDefault(proj)
	if err != nil {
		fmt.Print(gap)
		return fmt.Errorf("tasks are on, but the hub's default process was not applied: %w", err)
	}
	if applied == "" {
		fmt.Print(gap)
		return nil
	}
	fmt.Print(applied)
	if skills := hubSkillsGap(proj); skills != "" {
		fmt.Fprint(os.Stderr, "warning: "+skills)
	}
	return nil
}

// groupCmd configures a knowledge group: its charter ("about", handed to
// the curator for domain routing) and promotion policy ("domain" routes by
// charter; "all" mirrors every curated member fact into the group — the
// meta-project case). Config lives in the group's own DB, so sync carries
// it to every machine and the hub.
func groupCmd(args []string) error {
	usage := "usage: aimem group <name> [--about <charter>] [--policy all|domain]" +
		" [--chapter \"<name>: <which facts belong here>\"]... [--drop-chapter <name>]\n" +
		"       aimem group <name> --publish [--hub <hub>]   make this machine's config the hub's\n" +
		"       aimem group <name> --adopt [--hub <hub>]     replace this machine's config with the hub's\n" +
		"       aimem group <name> --hub <hub>               show this machine's and the hub's config side by side"
	if len(args) == 0 || strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("%s", usage)
	}
	name, rest := args[0], args[1:]
	fs := flag.NewFlagSet("group", flag.ExitOnError)
	about := fs.String("about", "", "group charter: what this group's shared domain is")
	policy := fs.String("policy", "", "promotion policy: all | domain")
	var chapters, drops, enable, disable multiFlag
	fs.Var(&chapters, "chapter", "add/update a knowledge-base chapter: \"<name>: <description>\" (repeatable)")
	fs.Var(&drops, "drop-chapter", "remove a knowledge-base chapter by name (repeatable)")
	fs.Var(&enable, "enable", "switch on an optional feature: "+strings.Join(curate.KnownFeatures, ", ")+" (repeatable)")
	fs.Var(&disable, "disable", "switch off an optional feature (repeatable)")
	publish := fs.Bool("publish", false, "write this machine's group config over the hub's (keys empty here are not sent)")
	adopt := fs.Bool("adopt", false, "write the hub's group config over this machine's")
	hubFlag := fs.String("hub", "", "the hub to publish to, adopt from or compare with (default: the one hub the group's projects use)")
	fs.Parse(rest)
	editing := *about != "" || *policy != "" || len(chapters)+len(drops)+len(enable)+len(disable) > 0
	converge := *publish || *adopt || *hubFlag != ""
	if (*publish && *adopt) || (converge && editing) {
		return fmt.Errorf("--publish and --adopt exclude each other, and neither they nor --hub take edit flags: edit first, then publish in a second call\n%s", usage)
	}
	gid, err := ident.GroupProject(name)
	if err != nil {
		return err
	}
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	db, err := reg.Open(gid)
	if err != nil {
		return err
	}
	switch {
	case *publish:
		return groupHubCmd(reg, db, name, gid, *hubFlag, "publish")
	case *adopt:
		return groupHubCmd(reg, db, name, gid, *hubFlag, "adopt")
	case *hubFlag != "":
		return groupHubCmd(reg, db, name, gid, *hubFlag, "compare")
	}
	if *policy != "" && *policy != "all" && *policy != "domain" {
		return fmt.Errorf("%s", usage)
	}
	if *about != "" {
		if err := db.SetMeta("about", *about); err != nil {
			return err
		}
	}
	if *policy != "" {
		if err := db.SetMeta("policy", *policy); err != nil {
			return err
		}
	}
	if len(chapters) > 0 || len(drops) > 0 {
		var cur []curate.Chapter
		if raw, _ := db.GetMeta("chapters"); raw != "" {
			_ = json.Unmarshal([]byte(raw), &cur)
		}
		for _, spec := range chapters {
			cname, cabout, ok := strings.Cut(spec, ":")
			cname = strings.TrimSpace(cname)
			cabout = strings.TrimSpace(cabout)
			if !ok || cname == "" || cabout == "" {
				return fmt.Errorf("--chapter wants \"<name>: <description>\", got %q", spec)
			}
			replaced := false
			for i := range cur {
				if cur[i].Name == cname {
					cur[i].About, replaced = cabout, true
				}
			}
			if !replaced {
				cur = append(cur, curate.Chapter{Name: cname, About: cabout})
			}
		}
		for _, d := range drops {
			cur = slices.DeleteFunc(cur, func(c curate.Chapter) bool { return c.Name == strings.TrimSpace(d) })
		}
		b, err := json.Marshal(cur)
		if err != nil {
			return err
		}
		if err := db.SetMeta("chapters", string(b)); err != nil {
			return err
		}
	}
	if len(enable) > 0 || len(disable) > 0 {
		var feats []string
		if raw, _ := db.GetMeta("features"); raw != "" {
			_ = json.Unmarshal([]byte(raw), &feats)
		}
		for _, f := range enable {
			if !slices.Contains(curate.KnownFeatures, f) {
				return fmt.Errorf("unknown feature %q (known: %s)", f, strings.Join(curate.KnownFeatures, ", "))
			}
			if !slices.Contains(feats, f) {
				feats = append(feats, f)
			}
		}
		for _, f := range disable {
			feats = slices.DeleteFunc(feats, func(x string) bool { return x == f })
		}
		b, _ := json.Marshal(feats)
		if err := db.SetMeta("features", string(b)); err != nil {
			return err
		}
	}
	curAbout, _ := db.GetMeta("about")
	curPolicy, _ := db.GetMeta("policy")
	if curPolicy == "" {
		curPolicy = "domain"
	}
	var curChapters []curate.Chapter
	rawChapters, _ := db.GetMeta("chapters")
	if rawChapters != "" {
		_ = json.Unmarshal([]byte(rawChapters), &curChapters)
	}
	var curFeatures []string
	rawFeatures, _ := db.GetMeta("features")
	if rawFeatures != "" {
		_ = json.Unmarshal([]byte(rawFeatures), &curFeatures)
	}
	// Distribute edits to the hub right away: nightly curation runs there
	// and must see current routing rules, not last sync's. The same
	// publish as --publish (non-empty keys only, the sync's client);
	// best-effort, since the local write already succeeded.
	if editing {
		publishAfterEdit(reg, db, name, gid)
	}
	return json.NewEncoder(os.Stdout).Encode(map[string]any{
		"group": name, "about": curAbout, "policy": curPolicy,
		"chapters": curChapters, "features": curFeatures,
	})
}

// loadEnvFile folds ~/.config/aimem/env into the process environment for
// AIMEM_* keys not already set. systemd units get the file via
// EnvironmentFile=; interactive invocations (aimem embed, curate, tui)
// historically saw none of it, so e.g. manual embedding failed unless the
// user exported the key by hand. Process env always wins.
func loadEnvFile() {
	home, err := os.UserHomeDir()
	if err != nil {
		return
	}
	raw, err := os.ReadFile(filepath.Join(home, ".config", "aimem", "env"))
	if err != nil {
		return
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.HasPrefix(k, "AIMEM_") || os.Getenv(k) != "" {
			continue
		}
		os.Setenv(k, strings.Trim(v, `"'`))
	}
}

// filterProjects narrows a project-id list to a comma-separated allowlist
// ("" = no filtering). Used by the export commands so a hub-partitioned
// sync only ships the projects bound to that hub.
func filterProjects(ids []string, only string) []string {
	if only == "" {
		return ids
	}
	allow := map[string]bool{}
	for _, id := range strings.Split(only, ",") {
		if id = strings.TrimSpace(id); id != "" {
			allow[id] = true
		}
	}
	var out []string
	for _, id := range ids {
		if allow[id] {
			out = append(out, id)
		}
	}
	return out
}

// multiFlag collects a repeatable string flag.
type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ", ") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// ftsRebuildCmd rebuilds the external-content FTS indexes from their
// base tables — the manual recovery for a desynchronized search index
// (retention runs this itself after VACUUM; see store.RebuildFTS).
func ftsRebuildCmd(args []string) error {
	fs := flag.NewFlagSet("fts-rebuild", flag.ExitOnError)
	p := projectFlag(fs, "project id")
	all := fs.Bool("all", false, "rebuild every database in the registry (projects, user, groups)")
	fs.Parse(args)
	if (*p == "") == !*all {
		return fmt.Errorf("usage: aimem fts-rebuild -p <project> | --all")
	}
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	ids := []string{*p}
	if *all {
		if ids, err = reg.Projects(); err != nil {
			return err
		}
	}
	for _, id := range ids {
		db, err := reg.OpenExisting(id)
		if err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		if err := db.RebuildFTS(); err != nil {
			return fmt.Errorf("%s: %w", id, err)
		}
		fmt.Fprintf(os.Stderr, "aimem: rebuilt search indexes for %s\n", id)
	}
	return nil
}

// dropProjectCmd deletes a whole project DB — via the running service so
// its open handle is released first; direct registry removal only when no
// service is up. Destructive: demands the exact id plus --yes.
func dropProjectCmd(args []string) error {
	fs := flag.NewFlagSet("drop-project", flag.ExitOnError)
	p := projectFlag(fs, "project id to delete (exact)")
	yes := fs.Bool("yes", false, "confirm deletion")
	fs.Parse(args)
	if *p == "" || !*yes {
		return fmt.Errorf("usage: aimem drop-project -p <project-id> --yes (deletes journal AND memories)")
	}
	req, err := http.NewRequest("DELETE", "http://aimem/v1/projects/"+url.PathEscape(*p), nil)
	if err != nil {
		return err
	}
	resp, err := client().Do(req)
	if err == nil {
		defer resp.Body.Close()
		body, _ := io.ReadAll(resp.Body)
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("service refused: %s", strings.TrimSpace(string(body)))
		}
		fmt.Println(strings.TrimSpace(string(body)))
		return nil
	}
	// No service running: drop directly.
	reg, rerr := store.NewRegistry(stateRoot())
	if rerr != nil {
		return rerr
	}
	defer reg.Close()
	if err := reg.Drop(*p); err != nil {
		return err
	}
	os.Remove(filepath.Join(stateRoot(), "curate", *p+".cursor"))
	fmt.Printf("{\"dropped\":%q}\n", *p)
	return nil
}

// docCmd synthesizes (or prints) a knowledge base's design document.
// Explicit runs work on any KB; --all regenerates only groups that opted
// in (feature "doc") and whose facts changed since the stored doc.
func docCmd(args []string) error {
	fs := flag.NewFlagSet("doc", flag.ExitOnError)
	p := projectFlag(fs, "KB project id (or pass a bare group name as the first argument)")
	all := fs.Bool("all", false, "regenerate every group KB with feature \"doc\" enabled")
	force := fs.Bool("force", false, "regenerate even when the doc is newer than every fact")
	show := fs.Bool("show", false, "print the stored document instead of regenerating")
	backend := fs.String("backend", envOr("AIMEM_CURATE_BACKEND", "claude"),
		"synthesis backend: claude | openai")
	model := fs.String("model", "", "synthesis model (default: haiku for claude, AIMEM_CURATE_MODEL for openai)")
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		if gid, err := ident.GroupProject(args[0]); err == nil {
			*p = gid
		}
		args = args[1:]
	}
	fs.Parse(args)
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	var targets []string
	switch {
	case *all:
		ids, err := reg.Projects()
		if err != nil {
			return err
		}
		for _, id := range ids {
			if !strings.HasPrefix(id, "group-") {
				continue
			}
			if db, err := reg.Open(id); err == nil && curate.FeatureEnabled(db, "doc") {
				targets = append(targets, id)
			}
		}
	case *p != "":
		targets = []string{*p}
	default:
		return fmt.Errorf("usage: aimem doc <group>|-p <kb-project> [--all] [--force] [--show]")
	}
	if *show {
		for _, id := range targets {
			db, err := reg.Open(id)
			if err != nil {
				return err
			}
			doc, _ := db.GetMeta("design_doc")
			if doc == "" {
				fmt.Fprintf(os.Stderr, "aimem: %s has no stored document yet (run `aimem doc`)\n", id)
				continue
			}
			fmt.Println(doc)
		}
		return nil
	}
	var syn curate.Synthesizer
	runModel := *model
	switch *backend {
	case "openai":
		if runModel == "" {
			runModel = os.Getenv("AIMEM_CURATE_MODEL")
		}
		if runModel == "" {
			return fmt.Errorf("openai backend needs --model or AIMEM_CURATE_MODEL")
		}
		ep, why := provider.Lookup(stateRoot(), runModel, "openai")
		if why != "" {
			return fmt.Errorf("no openai endpoint: %s", why)
		}
		syn = &curate.OpenAIExtractor{BaseURL: ep.BaseURL, APIKey: ep.Token, Model: ep.Model,
			Timeout: curate.DocSynthesisTimeout}
	case "claude":
		workDir := filepath.Join(stateRoot(), "curator-workdir")
		os.MkdirAll(workDir, 0o700)
		if runModel == "" {
			runModel = "haiku"
		}
		syn = &curate.ClaudeExtractor{Model: runModel, WorkDir: workDir,
			Timeout: curate.DocSynthesisTimeout}
	default:
		return fmt.Errorf("unknown backend %q (claude|openai)", *backend)
	}
	host, _ := os.Hostname()
	for _, id := range targets {
		db, err := reg.Open(id)
		if err != nil {
			return err
		}
		rep, err := curate.GenerateDoc(db, strings.TrimPrefix(id, "group-"), syn, *force)
		if err != nil {
			if _, refused := llmrate.AsRefusal(err); refused || !*all {
				return fmt.Errorf("doc %s: %w", id, err)
			}
			fmt.Fprintf(os.Stderr, "aimem: doc %s: %v\n", id, err)
			continue
		}
		if rep.Usage.InputTokens+rep.Usage.OutputTokens > 0 {
			_ = db.AddCurateRun(&store.CurateRun{
				TS: time.Now().UTC().Format(time.RFC3339), Host: host, Model: runModel,
				InputTokens: rep.Usage.InputTokens, OutputTokens: rep.Usage.OutputTokens,
				CostUSD: rep.Usage.CostUSD,
			})
		}
		out, _ := json.Marshal(rep)
		fmt.Println(string(out))
	}
	return nil
}

// dedupCmd retroactively folds near-identical memories (write-time dedup
// only guards NEW facts; twins from before v0.1.33 stay until swept).
func dedupCmd(args []string) error {
	fs := flag.NewFlagSet("dedup", flag.ExitOnError)
	p := projectFlag(fs, "project id (default: current directory's project)")
	all := fs.Bool("all", false, "sweep every project, including user/group memory DBs")
	sim := fs.Float64("sim", 0.90, "cosine similarity threshold")
	dry := fs.Bool("dry-run", false, "report pairs without folding")
	fs.Parse(args)
	// Vectors are compared per (model, dimension), so the sweep must use
	// the same key the writers used — not the bare model name.
	model := embed.ForRoot(stateRoot()).Key()
	if model == "" {
		return fmt.Errorf("dedup needs a working embedding model (vectors are compared per model): %s", embed.Why(stateRoot()))
	}
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	var projects []string
	switch {
	case *all:
		if projects, err = reg.Projects(); err != nil {
			return err
		}
	case *p != "":
		projects = []string{*p}
	default:
		id, err := ident.ProjectID(".")
		if err != nil {
			return err
		}
		projects = []string{id}
	}
	for _, proj := range projects {
		db, err := reg.Open(proj)
		if err != nil {
			return err
		}
		res, err := curate.DedupProject(db, model, *sim, *dry)
		if err != nil {
			return fmt.Errorf("dedup %s: %w", proj, err)
		}
		if *all && res.Folded == 0 {
			continue
		}
		fmt.Printf("== %s\n", proj)
		out, _ := json.MarshalIndent(res, "", "  ")
		fmt.Println(string(out))
	}
	return nil
}

// Group config (charter/policy/chapters/features) travels with sync as
// JSONL so every machine and the hub converge on the same routing rules.
// groupConfigKeys moved to store.GroupConfigKeys so the hub's sync
// endpoints and these CLI legs share ONE implementation of the
// fill-only / newest-wins rules (DESIGN-hub-sync).

func exportGroupConfigCmd(args []string) error {
	fs := flag.NewFlagSet("export-group-config", flag.ExitOnError)
	only := fs.String("projects", "", "comma-separated project ids to export (hub-partitioned sync)")
	fs.Parse(args)
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	ids, err := reg.Projects()
	if err != nil {
		return err
	}
	return store.ExportGroupConfig(reg, filterProjects(ids, *only), json.NewEncoder(os.Stdout))
}

// importGroupConfigCmd fills empty local keys from the peer and warns on
// divergence (meta has no timestamps, so a blind overwrite could undo a
// newer edit; the hub-push-on-write path keeps the hub current anyway).
func importGroupConfigCmd() error {
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	return importGroupConfigFrom(reg, os.Stdin, "")
}

// importGroupConfigFrom applies a config stream with the shared
// semantics (store.ImportGroupConfigRecord); messages go to stderr. A
// charter key that differs from the named hub's is reported with the
// two commands that converge it; the ssh legs (hub "") get the plain
// message, since publish and adopt go over the hub API only.
func importGroupConfigFrom(reg *store.Registry, r io.Reader, hub string) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec store.ConfigRecord
		if json.Unmarshal([]byte(line), &rec) != nil {
			continue
		}
		res := store.ImportGroupConfigRecord(reg, rec)
		switch {
		case res.Differs && hub != "":
			g := strings.TrimPrefix(rec.Project, "group-")
			fmt.Fprintf(os.Stderr, "aimem: group config %s/%s differs from hub %q (kept local): "+
				"`aimem group %s --adopt --hub %s` takes the hub's, `aimem group %s --publish --hub %s` makes this machine's the hub's\n",
				rec.Project, rec.Key, hub, g, hub, g, hub)
		case res.Msg != "":
			fmt.Fprintf(os.Stderr, "aimem: %s\n", res.Msg)
		}
	}
	return sc.Err()
}

// parseTokenCount accepts "500k", "2M", "1500000".
func parseTokenCount(v string) (int64, error) {
	mult := int64(1)
	switch {
	case strings.HasSuffix(v, "k"):
		mult, v = 1_000, strings.TrimSuffix(v, "k")
	case strings.HasSuffix(v, "m"):
		mult, v = 1_000_000, strings.TrimSuffix(v, "m")
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("bad token count %q", v)
	}
	return n * mult, nil
}

// parseCapValue accepts combined tokens ("500k", "2M"), separate
// directions ("in:2M", "out:300k", "in:2M,out:300k" — in/out prices and
// limits usually differ), or USD ("$5" / "5usd"). Empty/0 = clear.
func parseCapValue(v string) (*curate.Cap, error) {
	v = strings.TrimSpace(strings.ToLower(v))
	if v == "" || v == "0" || v == "unlimited" {
		return nil, nil
	}
	if strings.HasPrefix(v, "$") || strings.HasSuffix(v, "usd") {
		f, err := strconv.ParseFloat(strings.TrimSuffix(strings.TrimPrefix(v, "$"), "usd"), 64)
		if err != nil || f <= 0 {
			return nil, fmt.Errorf("bad USD cap %q", v)
		}
		return &curate.Cap{USD: f}, nil
	}
	c := &curate.Cap{}
	for _, part := range strings.Split(v, ",") {
		part = strings.TrimSpace(part)
		switch {
		case strings.HasPrefix(part, "in:"):
			n, err := parseTokenCount(strings.TrimPrefix(part, "in:"))
			if err != nil {
				return nil, err
			}
			c.TokensIn = n
		case strings.HasPrefix(part, "out:"):
			n, err := parseTokenCount(strings.TrimPrefix(part, "out:"))
			if err != nil {
				return nil, err
			}
			c.TokensOut = n
		default:
			n, err := parseTokenCount(part)
			if err != nil {
				return nil, err
			}
			c.Tokens = n
		}
	}
	return c, nil
}

// budgetCmd: show or edit curation spend limits. Default scope is the
// GLOBAL budget (user DB, counts all projects); -p makes a per-project
// override that counts only that project.
func budgetCmd(args []string) error {
	fs := flag.NewFlagSet("budget", flag.ExitOnError)
	p := projectFlag(fs, "project id: set/show a per-project override (default: global)")
	daily := fs.String("daily", "", "daily cap: tokens (500k) or USD ($2); 0=clear")
	weekly := fs.String("weekly", "", "weekly cap")
	monthly := fs.String("monthly", "", "monthly cap")
	unlimited := fs.Bool("unlimited", false, "remove the budget entirely")
	reset := fs.Bool("reset", false, "restart the current windows (history kept)")
	fs.Parse(args)

	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	scope := store.UserScopeProject
	if *p != "" {
		scope = *p
	}
	db, err := reg.Open(scope)
	if err != nil {
		return err
	}
	// Load current (for edit-in-place semantics).
	var b curate.Budget
	if raw, _ := db.GetMeta("budget"); raw != "" {
		json.Unmarshal([]byte(raw), &b)
	}
	changed := false
	if *unlimited {
		if err := curate.SaveBudget(db, nil); err != nil {
			return err
		}
		fmt.Printf("budget removed (%s)\n", scope)
		return nil
	}
	for _, wc := range []struct {
		val string
		dst **curate.Cap
	}{{*daily, &b.Daily}, {*weekly, &b.Weekly}, {*monthly, &b.Monthly}} {
		if wc.val == "" {
			continue
		}
		cap, err := parseCapValue(wc.val)
		if err != nil {
			return err
		}
		*wc.dst = cap
		changed = true
	}
	if *reset {
		b.Epoch = time.Now().UTC().Format(time.RFC3339)
		changed = true
	}
	if changed {
		if err := curate.SaveBudget(db, &b); err != nil {
			return err
		}
	}
	// Show: caps and current window usage.
	global := *p == ""
	target := db
	if !global {
		target, _ = reg.Open(*p)
	}
	fmt.Printf("budget scope: %s%s\n", scope, map[bool]string{true: " (global, counts all projects)", false: ""}[global])
	if b.Epoch != "" {
		fmt.Printf("epoch (last reset): %s\n", b.Epoch)
	}
	now := time.Now()
	for _, wc := range []struct {
		name string
		cap  *curate.Cap
	}{{"daily", b.Daily}, {"weekly", b.Weekly}, {"monthly", b.Monthly}} {
		inTok, outTok, usd, err := curate.WindowUsage(reg, target, global, wc.name, now, b.Epoch)
		if err != nil {
			return err
		}
		lim := "unlimited"
		if wc.cap != nil {
			var parts []string
			if wc.cap.Tokens > 0 {
				parts = append(parts, fmt.Sprintf("%d tokens", wc.cap.Tokens))
			}
			if wc.cap.TokensIn > 0 {
				parts = append(parts, fmt.Sprintf("in %d", wc.cap.TokensIn))
			}
			if wc.cap.TokensOut > 0 {
				parts = append(parts, fmt.Sprintf("out %d", wc.cap.TokensOut))
			}
			if wc.cap.USD > 0 {
				parts = append(parts, fmt.Sprintf("$%.2f", wc.cap.USD))
			}
			if len(parts) > 0 {
				lim = strings.Join(parts, ", ")
			}
		}
		fmt.Printf("%-8s used %8d in / %7d out / $%.4f   limit: %s\n",
			wc.name, inTok, outTok, usd, lim)
	}
	return nil
}

// submitCmd reads a {"project_id","event"} payload on stdin and submits it
// through the spool-backed adapter path. Always exits 0 on spool fallback
// (fail-open for the coding client).
func submitCmd() error {
	if teamsession.Active() {
		return nil // team conversation: knowledge capture is off (E5b)
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	var p adapter.Payload
	if err := json.Unmarshal(raw, &p); err != nil {
		return fmt.Errorf("stdin is not a valid payload: %w", err)
	}
	if err := p.ResolveProjectID(); err != nil {
		return err
	}
	_, err = adapter.NewClient(stateRoot()).Submit(&p)
	return err
}

// submitClaudeCmd is the Stop/StopFailure hook entrypoint.
func submitClaudeCmd() error {
	if teamsession.Active() {
		return nil // team conversation: knowledge capture is off (E5b)
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	p, err := adapter.BuildClaudeEvent(raw)
	if err != nil {
		return err
	}
	_, err = adapter.NewClient(stateRoot()).WithDeadline(adapter.HookDeadline()).Submit(p)
	return err
}

// submitCodexCmd is the Codex CLI Stop/PreCompact hook entrypoint.
func submitCodexCmd() error {
	if teamsession.Active() {
		return nil // team conversation: knowledge capture is off (E5b)
	}
	raw, err := io.ReadAll(io.LimitReader(os.Stdin, 1<<20))
	if err != nil {
		return err
	}
	p, err := adapter.BuildCodexEvent(raw)
	if err != nil {
		return err
	}
	_, err = adapter.NewClient(stateRoot()).WithDeadline(adapter.HookDeadline()).Submit(p)
	return err
}

// exportEventsCmd dumps journal events as JSONL payloads. It reads the
// databases directly (WAL allows concurrent readers), so it works whether or
// not the service is running.
func exportEventsCmd(args []string) error {
	fs := flag.NewFlagSet("export-events", flag.ExitOnError)
	p := projectFlag(fs, "project id (default: all projects)")
	only := fs.String("projects", "", "comma-separated project ids to export (hub-partitioned sync)")
	since := fs.String("since", "", "only events with id greater than this cursor")
	fs.Parse(args)
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	projects := []string{*p}
	if *p == "" {
		if projects, err = reg.Projects(); err != nil {
			return err
		}
		projects = filterProjects(projects, *only)
	}
	for _, id := range projects {
		db, err := reg.Open(id)
		if err != nil {
			return err
		}
		if err := db.DumpSince(os.Stdout, *since); err != nil {
			return err
		}
	}
	return nil
}

// importEventsCmd submits JSONL payloads from stdin through the spool-backed
// adapter path. Idempotency keys make re-imports and overlapping dumps safe.
func importEventsCmd() error {
	submitted, spooled, failed, _, err := importEventsFrom(os.Stdin)
	if err != nil {
		return err
	}
	fmt.Printf(`{"submitted":%d,"spooled":%d,"failed":%d}`+"\n", submitted, spooled, failed)
	if failed > 0 {
		return fmt.Errorf("%d record(s) failed", failed)
	}
	return nil
}

// importEventsFrom lands a JSONL event stream locally — the shared core
// of `import-events` (ssh legs) and the HTTP sync pull.
func importEventsFrom(r io.Reader) (submitted, spooled, failed int, end *int, err error) {
	c := adapter.NewClient(stateRoot())
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		// Stream terminator (hub v0.3.24+, requested with ?end=1): carries
		// the count of records the hub actually sent, so the sync path can
		// tell a complete stream from a truncated one. Not an event — never
		// imported. Absent in plain files, harmlessly recognized if present.
		if strings.Contains(line, `"sync_end"`) {
			var t struct {
				SyncEnd bool `json:"sync_end"`
				Events  int  `json:"events"`
			}
			if json.Unmarshal([]byte(line), &t) == nil && t.SyncEnd {
				end = &t.Events
				continue
			}
		}
		var p adapter.Payload
		if err := json.Unmarshal([]byte(line), &p); err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "aimem: skipping bad line: %v\n", err)
			continue
		}
		// Anti-entropy import: store locally, never re-broadcast. See
		// adapter.SubmitLocal — pushing here would ship a peer's events
		// to THIS machine's default hub and break hub partitioning.
		sp, err := c.SubmitLocal(&p)
		switch {
		case err != nil:
			failed++
			fmt.Fprintf(os.Stderr, "aimem: %v\n", err)
		case sp:
			spooled++
		default:
			submitted++
		}
	}
	return submitted, spooled, failed, end, sc.Err()
}

// syncCmd merges journals with a remote machine over ssh, both directions.
// Events are append-only with globally stable idempotency keys, so each
// direction is a pure union; running sync repeatedly is safe.
func syncCmd(args []string) error {
	usage := `usage: aimem sync <ssh-destination>        sync everything with one peer
       aimem sync --hub <name> [dest]      sync only that hub's projects (dest from hub config)
       aimem sync --all-hubs               sync every hub that has a sync destination`
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	hubName := fs.String("hub", "", "sync only the named hub's bound projects")
	allHubs := fs.Bool("all-hubs", false, "sync every configured hub with a sync destination")
	fs.Parse(args)
	rest := fs.Args()
	root := stateRoot()
	switch {
	case *allHubs:
		hubs, def := adapter.LoadHubs(root)
		if hubs == nil {
			return fmt.Errorf("no hub configured")
		}
		warnOrphanBindings(hubs)
		var errs []string
		for _, name := range slices.Sorted(maps.Keys(hubs)) {
			if err := syncHub(name, hubs[name], def, ""); err != nil {
				if errors.Is(err, errNoSyncTransport) {
					fmt.Fprintf(os.Stderr, "aimem: hub %q has no sync transport — skipped\n", name)
					continue
				}
				errs = append(errs, fmt.Sprintf("%s: %v", name, err))
			}
		}
		if len(errs) > 0 {
			return fmt.Errorf("sync failed: %s", strings.Join(errs, "; "))
		}
		return nil
	case *hubName != "":
		hubs, def := adapter.LoadHubs(root)
		h, ok := hubs[*hubName]
		if !ok {
			return fmt.Errorf("no hub named %q", *hubName)
		}
		warnOrphanBindings(hubs)
		dest := ""
		if len(rest) > 0 {
			dest = rest[0]
		}
		if err := syncHub(*hubName, h, def, dest); err != nil {
			if errors.Is(err, errNoSyncTransport) {
				return fmt.Errorf("hub %q has neither an API URL nor an ssh sync destination (aimem hub add %s <url> <token> [--sync <ssh-dest>])", *hubName, *hubName)
			}
			return err
		}
		return nil
	case len(rest) >= 1:
		// Legacy whole-registry sync. With several hubs configured this
		// would cross-pollinate their data — refuse and point at --hub.
		if hubs, _ := adapter.LoadHubs(root); len(hubs) > 1 {
			return fmt.Errorf("multiple hubs configured — use `aimem sync --hub <name>` (or --all-hubs) so each hub only receives its own projects")
		}
		return syncOne(rest[0], "", "")
	}
	return fmt.Errorf("%s", usage)
}

// syncOne merges journals, memories, and group config with one ssh peer.
// A non-empty hubName restricts the push legs to the projects bound to
// that hub (see hubProjects) — the partition that keeps separate hubs'
// data separate. Pull legs need no filter: the peer only holds its own.
func syncOne(dest, hubName, def string) error {
	// AIMEM_SSH_OPTS supplies identity/config flags for unattended sync,
	// e.g. "-i ~/.ssh/aimem_hub -o BatchMode=yes".
	sshOpts := os.Getenv("AIMEM_SSH_OPTS")
	remoteBin := os.Getenv("AIMEM_REMOTE_BIN")
	if remoteBin == "" {
		remoteBin = "$HOME/.local/bin/aimem"
	}
	filter := ""
	if hubName != "" {
		reg, err := store.NewRegistry(stateRoot())
		if err != nil {
			return err
		}
		ids, err := hubProjects(reg, hubName, def)
		reg.Close()
		if err != nil {
			return err
		}
		filter = fmt.Sprintf(" --projects %q", strings.Join(ids, ","))
	}
	// Incremental cursors per peer: only events newer than the last synced
	// id cross the wire, minus a 1h overlap window so cross-machine clock
	// skew cannot hide events (idempotent import makes the overlap free).
	pushCur := readCursor(dest, "push")
	pullCur := readCursor(dest, "pull")
	const overlap = time.Hour
	fmt.Fprintf(os.Stderr, "aimem: pushing local events to %s\n", dest)
	// The remote command is single-quoted so $HOME expands on the remote
	// side, not in the local pipeline shell.
	push := pipeline(
		fmt.Sprintf(`"%s" export-events --since %q%s | ssh %s %q '%s import-events'`,
			selfPath(), uuidv7.ShiftBack(pushCur, overlap), filter, sshOpts, dest, remoteBin))
	push.Stdout, push.Stderr = os.Stdout, os.Stderr
	if err := push.Run(); err != nil {
		return fmt.Errorf("push failed: %w", err)
	}
	if m, err := localMaxEventID(); err == nil && m != "" {
		writeCursor(dest, "push", m)
	}
	fmt.Fprintf(os.Stderr, "aimem: pulling remote events from %s\n", dest)
	pull := pipeline(
		fmt.Sprintf(`ssh %s %q '%s export-events --since "%s"' | "%s" import-events`,
			sshOpts, dest, remoteBin, uuidv7.ShiftBack(pullCur, overlap), selfPath()))
	pull.Stdout, pull.Stderr = os.Stdout, os.Stderr
	if err := pull.Run(); err != nil {
		return fmt.Errorf("pull failed: %w", err)
	}
	// UUIDv7 ids are globally time-ordered, so after a successful pull the
	// local max bounds everything we have seen from this peer too.
	if m, err := localMaxEventID(); err == nil && m != "" {
		writeCursor(dest, "pull", m)
	}
	// Curated memories sync the same way; the import side merges staleness
	// (expiry/supersession wins) so forgotten facts never resurrect.
	fmt.Fprintf(os.Stderr, "aimem: syncing memories with %s\n", dest)
	memPush := pipeline(
		fmt.Sprintf(`"%s" export-memories%s | ssh %s %q '%s import-memories'`, selfPath(), filter, sshOpts, dest, remoteBin))
	memPush.Stdout, memPush.Stderr = os.Stdout, os.Stderr
	if err := memPush.Run(); err != nil {
		return fmt.Errorf("memory push failed: %w", err)
	}
	memPull := pipeline(
		fmt.Sprintf(`ssh %s %q '%s export-memories' | "%s" import-memories`, sshOpts, dest, remoteBin, selfPath()))
	memPull.Stdout, memPull.Stderr = os.Stdout, os.Stderr
	if err := memPull.Run(); err != nil {
		return fmt.Errorf("memory pull failed: %w", err)
	}
	// Group config (charter/policy/chapters) rides along so routing rules
	// converge everywhere. Best-effort: an old peer binary without these
	// subcommands must not fail the whole sync.
	cfgPush := pipeline(
		fmt.Sprintf(`"%s" export-group-config%s | ssh %s %q '%s import-group-config'`, selfPath(), filter, sshOpts, dest, remoteBin))
	cfgPush.Stdout, cfgPush.Stderr = os.Stdout, os.Stderr
	if err := cfgPush.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "aimem: group config push skipped:", err)
	}
	cfgPull := pipeline(
		fmt.Sprintf(`ssh %s %q '%s export-group-config' | "%s" import-group-config`, sshOpts, dest, remoteBin, selfPath()))
	cfgPull.Stdout, cfgPull.Stderr = os.Stdout, os.Stderr
	if err := cfgPull.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "aimem: group config pull skipped:", err)
	}
	postSyncEmbed()
	return nil
}

// postSyncEmbed backfills embeddings after a successful sync of either
// transport: freshly pulled facts are BM25-only until embedded, and
// waiting for a manual `aimem embed` would leave hybrid recall blind to
// them. Best-effort — the sync itself already succeeded.
func postSyncEmbed() {
	c := embed.ForRoot(stateRoot())
	if c == nil {
		// Unset model = embeddings deliberately off, nothing to say. A
		// SET model that cannot resolve is a misconfiguration: say so
		// rather than let pulled facts stay BM25-only in silence.
		if os.Getenv("AIMEM_EMBED_MODEL") != "" {
			fmt.Fprintf(os.Stderr, "aimem sync: embeddings skipped: %s\n", embed.Why(stateRoot()))
		}
		return
	}
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return
	}
	defer reg.Close()
	if projects, err := reg.Projects(); err == nil {
		if _, err := embedProjects(reg, c, projects, 64); err != nil {
			fmt.Fprintln(os.Stderr, "aimem: post-sync embed:", err)
		}
	}
}

// pipeline runs script, an ssh sync leg of the form `<left> | <right>`,
// under bash with pipefail, so the leg fails when either side does. Without
// it the leg's status was the right side's alone: a local export that ended
// early gave the remote import a clean end of input, the push "succeeded",
// and its cursor moved past events never sent; a peer's export that ended
// early, or a dropped connection, did the same to the pull. pipefail is an
// option of the local bash only: nothing on the wire changes, and an older
// peer reports a failed export through ssh's status as it always has.
func pipeline(script string) *exec.Cmd {
	return exec.Command("bash", "-c", "set -o pipefail; "+script)
}

func cursorPath(dest, dir string) string {
	sum := sha256.Sum256([]byte(dest))
	return filepath.Join(stateRoot(), "sync",
		fmt.Sprintf("%s-%s.cursor", hex.EncodeToString(sum[:6]), dir))
}

func readCursor(dest, dir string) string {
	b, err := os.ReadFile(cursorPath(dest, dir))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeCursor(dest, dir, val string) {
	p := cursorPath(dest, dir)
	os.MkdirAll(filepath.Dir(p), 0o700)
	os.WriteFile(p, []byte(val+"\n"), 0o600)
}

// localMaxEventID scans all project journals for the newest event id.
func localMaxEventID() (string, error) {
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return "", err
	}
	defer reg.Close()
	ids, err := reg.Projects()
	if err != nil {
		return "", err
	}
	max := ""
	for _, id := range ids {
		db, err := reg.Open(id)
		if err != nil {
			continue
		}
		if m, err := db.MaxEventID(); err == nil && m > max {
			max = m
		}
	}
	return max, nil
}

// selfPathOverride, when set, is the binary the ssh sync's legs run
// locally in place of this one: the tests' stand-in, since the test binary
// does not answer export-events.
var selfPathOverride string

func selfPath() string {
	if selfPathOverride != "" {
		return selfPathOverride
	}
	if p, err := os.Executable(); err == nil {
		return p
	}
	return "aimem"
}

// memoryScope resolves -p/-u flags to a project id; -u means the reserved
// cross-project user scope, and a bare command defaults to the cwd project.
func memoryScope(p string, user bool) (string, error) {
	if user {
		return store.UserScopeProject, nil
	}
	if p != "" {
		return p, nil
	}
	return ident.ProjectID(".")
}

func memoryCmd(cmd string, args []string) error {
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	p := projectFlag(fs, "project id (default: current directory's project)")
	u := fs.Bool("u", false, "user scope (cross-project)")
	q := fs.String("q", "", "recall query")
	id := fs.String("id", "", "memory id")
	n := fs.Int("n", 0, "token budget / limit")
	all := fs.Bool("a", false, "include stale memories")
	kind := fs.String("kind", "", "memory kind (fact|decision|convention|preference|solution|reference)")
	tag := fs.String("tag", "", "recall: filter by tag")
	tags := fs.String("tags", "", "remember: comma-separated tags")
	to := fs.String("to", "", "link: target memory id")
	rel := fs.String("rel", "related", "link: relation")
	fs.Parse(args)
	proj, err := memoryScope(*p, *u)
	if err != nil {
		return err
	}
	base := "/v1/projects/" + url.PathEscape(proj) + "/memories"
	text := strings.Join(fs.Args(), " ")
	switch cmd {
	case "remember":
		if text == "" {
			return fmt.Errorf("usage: aimem remember [-p|-u] <text>")
		}
		var tagList []string
		if *tags != "" {
			tagList = strings.Split(*tags, ",")
		}
		return postJSON(base, map[string]any{
			"text": text, "actor": "cli", "kind": *kind, "tags": tagList,
		})
	case "recall":
		if *q == "" {
			return fmt.Errorf("-q <query> is required")
		}
		return getJSON(base + fmt.Sprintf("/recall?q=%s&budget=%d&tag=%s&kind=%s",
			url.QueryEscape(*q), *n, url.QueryEscape(*tag), url.QueryEscape(*kind)))
	case "memories":
		suffix := ""
		if *all {
			suffix = "?stale=1"
		}
		return getJSON(base + suffix)
	case "forget":
		if *id == "" {
			return fmt.Errorf("--id is required")
		}
		return postJSON(base+"/"+url.PathEscape(*id)+"/forget", map[string]any{"actor": "cli"})
	case "supersede":
		if *id == "" || text == "" {
			return fmt.Errorf("usage: aimem supersede [-p|-u] --id <id> <new text>")
		}
		return postJSON(base+"/"+url.PathEscape(*id)+"/supersede",
			map[string]any{"text": text, "actor": "cli"})
	case "link":
		if *id == "" || *to == "" {
			return fmt.Errorf("--id and --to are required")
		}
		return postJSON(base+"/"+url.PathEscape(*id)+"/link",
			map[string]any{"to": *to, "rel": *rel, "actor": "cli"})
	case "pin", "unpin":
		if *id == "" {
			return fmt.Errorf("--id is required")
		}
		return postJSON(base+"/"+url.PathEscape(*id)+"/pin",
			map[string]any{"pinned": cmd == "pin", "actor": "cli"})
	case "untag":
		if *id == "" || *tag == "" {
			return fmt.Errorf("usage: aimem untag [-p|-u] --id <id> --tag <tag>")
		}
		return postJSON(base+"/"+url.PathEscape(*id)+"/untag", map[string]any{"tag": *tag})
	}
	return nil
}

func exportMemoriesCmd(args []string) error {
	fs := flag.NewFlagSet("export-memories", flag.ExitOnError)
	p := projectFlag(fs, "project id (default: all projects)")
	only := fs.String("projects", "", "comma-separated project ids to export (hub-partitioned sync)")
	fs.Parse(args)
	reg, err := store.NewRegistry(stateRoot())
	if err != nil {
		return err
	}
	defer reg.Close()
	projects := []string{*p}
	if *p == "" {
		if projects, err = reg.Projects(); err != nil {
			return err
		}
		projects = filterProjects(projects, *only)
	}
	enc := json.NewEncoder(os.Stdout)
	for _, id := range projects {
		db, err := reg.Open(id)
		if err != nil {
			return err
		}
		if err := db.DumpMemories(enc); err != nil {
			return err
		}
		// Curation run history syncs alongside memories (id-idempotent),
		// so every machine's dashboard sees hub-side maintenance cost.
		runs, err := db.CurateRuns()
		if err != nil {
			return err
		}
		for i := range runs {
			if err := enc.Encode(map[string]any{"project_id": id, "curate_run": runs[i]}); err != nil {
				return err
			}
		}
	}
	return nil
}

func importMemoriesCmd() error {
	imported, failed, err := importMemoriesFrom(os.Stdin)
	if err != nil {
		return err
	}
	fmt.Printf(`{"imported":%d,"failed":%d}`+"\n", imported, failed)
	if failed > 0 {
		return fmt.Errorf("%d memory record(s) failed", failed)
	}
	return nil
}

// importMemoriesFrom merges a JSONL memory/curate-run stream through
// the local service — shared by `import-memories` and the HTTP sync
// pull.
func importMemoriesFrom(r io.Reader) (imported, failed int, err error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1024*1024), 16*1024*1024)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var rec struct {
			ProjectID string          `json:"project_id"`
			Memory    json.RawMessage `json:"memory"`
			CurateRun json.RawMessage `json:"curate_run"`
		}
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			failed++
			continue
		}
		var err error
		if len(rec.CurateRun) > 0 {
			err = postJSONQuiet("/v1/projects/"+url.PathEscape(rec.ProjectID)+"/curate-runs/import",
				map[string]any{"run": json.RawMessage(rec.CurateRun)})
		} else {
			err = postJSONQuiet("/v1/projects/"+url.PathEscape(rec.ProjectID)+"/memories/import",
				map[string]any{"memory": json.RawMessage(rec.Memory)})
		}
		if err != nil {
			failed++
			fmt.Fprintf(os.Stderr, "aimem: %v\n", err)
			continue
		}
		imported++
	}
	return imported, failed, sc.Err()
}

func postJSONQuiet(path string, body any) error {
	b, err := json.Marshal(body)
	if err != nil {
		return err
	}
	resp, err := client().Post("http://aimem"+path, "application/json", strings.NewReader(string(b)))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode >= 400 {
		return fmt.Errorf("HTTP %d on %s", resp.StatusCode, path)
	}
	return nil
}

func mcpCmd(args []string) error {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	p := projectFlag(fs, "project id (default: derived from cwd)")
	fs.Parse(args)
	proj := *p
	var groups []string
	if proj == "" {
		var err error
		if proj, groups, err = mcp.DefaultProject(); err != nil {
			return err
		}
	}
	return mcp.Serve(client(), proj, groups)
}

// curateCmd runs one knowledge-curation pass (async extraction, Phase 5b).
// clipLine keeps a conflict line readable in a terminal log.
func clipLine(s string) string {
	s = strings.ReplaceAll(s, "\n", " ")
	if len(s) > 120 {
		return s[:120] + "..."
	}
	return s
}

// curateBackendImpl is a curation backend: both kinds extract facts and
// complete free prompts.
type curateBackendImpl interface {
	curate.Extractor
	curate.Synthesizer
}

// curateBackend resolves the curation backend and the model name run
// history records. model defaults to AIMEM_CURATE_MODEL. A registry
// binding decides the backend by its provider's kind (so the GUI can
// select the claude CLI: bind e.g. claude/haiku and pick it as curate
// model); backend (claude|openai) applies only to unbound models. Payloads
// use the resolved upstream name; run history keeps the local alias for
// attribution.
//
// An error of it is an errBackend.
func curateBackend(root, model, backend string) (curateBackendImpl, string, error) {
	// Run the claude turn from a scratch workdir so the curator's own
	// claude session doesn't checkpoint into a real project's journal.
	claudeEx := func(m string) curateBackendImpl {
		workDir := filepath.Join(root, "curator-workdir")
		os.MkdirAll(workDir, 0o700)
		return &curate.ClaudeExtractor{Model: m, WorkDir: workDir}
	}
	m := model
	if m == "" {
		m = os.Getenv("AIMEM_CURATE_MODEL")
	}
	ep, isBound, why := provider.ResolveBound(root, m)
	if isBound && why != "" {
		// A binding that cannot be honored never falls through to the
		// backend choice: that would run the model on the wrong service.
		return nil, "", &errBackend{text: "no curate endpoint: " + why}
	}
	if isBound {
		if ep.Kind == "claude" {
			return claudeEx(ep.Model), m, nil
		}
		return &curate.OpenAIExtractor{BaseURL: ep.BaseURL, APIKey: ep.Token, Model: ep.Model}, m, nil
	}
	switch backend {
	case "openai":
		if m == "" {
			return nil, "", &errBackend{text: "openai backend needs --model or AIMEM_CURATE_MODEL", unset: true}
		}
		ep, why := provider.Lookup(root, m, "openai")
		if why != "" {
			// The model has no binding, so what is missing is the key.
			return nil, "", &errBackend{text: "no openai endpoint: " + why, unset: true}
		}
		return &curate.OpenAIExtractor{BaseURL: ep.BaseURL, APIKey: ep.Token, Model: ep.Model}, m, nil
	case "claude":
		if m == "" {
			m = "haiku"
		}
		return claudeEx(m), m, nil
	}
	return nil, "", &errBackend{text: fmt.Sprintf("unknown backend %q (claude|openai)", backend)}
}

// errBackend is a model no provider serves. unset says that no model or no
// key is set at all, as on a hub where nobody switched curation on.
type errBackend struct {
	text  string
	unset bool
}

func (e *errBackend) Error() string { return e.text }

// backendErrorKind reports whether err is an errBackend, and its unset.
func backendErrorKind(err error) (unset, ok bool) {
	var e *errBackend
	if ok = errors.As(err, &e); ok {
		unset = e.unset
	}
	return unset, ok
}

func curateCmd(args []string) error {
	fs := flag.NewFlagSet("curate", flag.ExitOnError)
	p := projectFlag(fs, "project id (default: current directory's project)")
	dry := fs.Bool("dry-run", false, "print proposals without writing or advancing the cursor")
	maxFacts := fs.Int("max", curate.DefaultMaxFacts, "max facts per run")
	maxEvents := fs.Int("events", curate.DefaultMaxEvents, "max journal events consumed per run")
	force := fs.Bool("force", false, "bypass budget caps for this run")
	rounds := fs.Int("rounds", 10, "max passes per project while the journal backlog lasts")
	backend := fs.String("backend", envOr("AIMEM_CURATE_BACKEND", "claude"),
		"extraction backend: claude (headless subscription CLI) or openai (LiteLLM/OpenAI-compatible API)")
	model := fs.String("model", "", "extraction model (default: haiku for claude backend, AIMEM_CURATE_MODEL for openai)")
	all := fs.Bool("all", false, "curate every project journal in the registry (skips user/group memory DBs)")
	rewind := fs.String("rewind", "", "set the curation cursor and exit (no LLM call): an event id to replay FROM (inclusive), or 'start' for the whole journal")
	fs.Parse(args)
	root := stateRoot()
	// Only a real run over all projects is recorded for the health view.
	run := &allRun{}
	recorded := *all && !*dry && *rewind == ""
	reg, err := store.NewRegistry(root)
	if err != nil {
		if recorded {
			run.record(root, nil, err)
		}
		return err
	}
	if *rewind != "" {
		defer reg.Close()
		if *all || *p == "" {
			return fmt.Errorf("--rewind needs an explicit -p <project> (never --all)")
		}
		if _, err := reg.OpenExisting(*p); err != nil {
			return fmt.Errorf("no such project %q: %w", *p, err)
		}
		cur := ""
		if *rewind != "start" {
			// The cursor is exclusive (next run reads id > cursor), so to
			// replay FROM the named event inclusively, step just behind it.
			cur = uuidv7.ShiftBack(*rewind, time.Millisecond)
			if cur == "" {
				return fmt.Errorf("--rewind wants an event id (UUIDv7) or 'start', got %q", *rewind)
			}
		}
		if err := curate.SetCursor(root, *p, cur); err != nil {
			return err
		}
		if cur == "" {
			fmt.Fprintf(os.Stderr, "aimem: curation cursor for %s reset to the start of the journal\n", *p)
		} else {
			fmt.Fprintf(os.Stderr, "aimem: curation cursor for %s rewound to replay from %s\n", *p, *rewind)
		}
		return nil
	}
	defer reg.Close()
	err = curateProjects(reg, root, run, curateArgs{all: *all, project: *p, model: *model, backend: *backend, rounds: *rounds,
		opts: curate.RunOpts{DryRun: *dry, MaxFacts: *maxFacts, MaxEvents: *maxEvents, Force: *force}})
	if recorded {
		run.record(root, reg, err)
	}
	return err
}

// curateArgs is what curateCmd's flags ask for.
type curateArgs struct {
	all                     bool
	project, model, backend string
	rounds                  int
	opts                    curate.RunOpts
}

// curateProjects is curateCmd's pass over the projects; run gathers how it
// goes.
func curateProjects(reg *store.Registry, root string, run *allRun, a curateArgs) error {
	var projects []string
	switch {
	case a.all:
		ids, err := reg.Projects()
		if err != nil {
			return err
		}
		for _, id := range ids {
			// memory-only DBs hold no journal events to distill; the curator's
			// scratch workdir journals its own extraction turns — recursing on
			// those just re-curates the curator
			if id == store.UserScopeProject || strings.HasPrefix(id, "group-") ||
				strings.HasPrefix(id, "curator-workdir-") {
				continue
			}
			// Partitioning is the feature: a copy that arrived here by sync
			// but belongs to another hub must not be curated here too.
			// Only an explicit binding on BOTH sides suppresses a project,
			// so unnamed hubs and unbound projects behave exactly as before.
			if me := os.Getenv("AIMEM_HUB_NAME"); me != "" {
				if db, err := reg.Open(id); err == nil {
					if owner, _ := db.GetMeta("hub"); owner != "" && owner != me {
						fmt.Fprintf(os.Stderr, "aimem: curate skip %s (bound to hub %q, this hub is %q)\n", id, owner, me)
						continue
					}
				}
			}
			projects = append(projects, id)
		}
	case a.project != "":
		projects = []string{a.project}
	default:
		id, err := ident.ProjectID(".")
		if err != nil {
			return err
		}
		projects = []string{id}
	}
	ex, runModel, err := curateBackend(root, a.model, a.backend)
	if err != nil {
		return err
	}
	// Semantic dedup rides on the embedding config when present; disable
	// or tune with AIMEM_DEDUP_SIM (0 = off, default 0.90).
	dedupSim := 0.90
	if v, err := strconv.ParseFloat(os.Getenv("AIMEM_DEDUP_SIM"), 64); err == nil {
		dedupSim = v
	}
	var embedder curate.Embedder
	embedModel := ""
	if c := embed.ForRoot(root); c != nil && dedupSim > 0 {
		embedder, embedModel = c, c.Key()
	}
	opts := a.opts
	opts.Model, opts.Embedder, opts.EmbedModel, opts.DedupSim = runModel, embedder, embedModel, dedupSim
	for i, proj := range projects {
		// Active development outruns a single capped pass (one nightly run
		// x 10 facts starves busy projects), so drain the backlog: keep
		// running while full batches keep coming, bounded by --rounds and
		// still subject to the budget gate on every round.
		for round := 1; ; round++ {
			rep, err := curate.Run(reg, root, proj, ex, opts)
			if err != nil {
				// A refusal of the provider account would refuse every
				// further store too: stop the run at the first one.
				if _, refused := llmrate.AsRefusal(err); refused || !a.all {
					run.fail(proj, round > 1, err, projects[i+1:])
					return err
				}
				run.fail(proj, round > 1, err, nil)
				fmt.Fprintf(os.Stderr, "aimem: curate %s: %v\n", proj, err)
				break
			}
			if round == 1 && rep.EventsRead > 0 {
				run.read()
			}
			out, _ := json.MarshalIndent(rep, "", "  ")
			if a.all || round > 1 {
				fmt.Printf("== %s (round %d)\n", proj, round)
			}
			fmt.Println(string(out))
			// Loud, not automatic: a guardrail's clean [] and a legitimate
			// "nothing qualifies" look identical, so flag for a human and
			// never rewind the cursor on our own.
			// Every automatic rewrite of an existing fact is announced:
			// a supersession triggered by a similarity heuristic must
			// never happen out of sight.
			for _, c := range rep.Conflicts {
				fmt.Fprintf(os.Stderr, "aimem: curate %s: %s %s (sim %.3f)\n  old: %s\n  new: %s\n",
					proj, c.Action, c.OldID, c.Sim, clipLine(c.OldText), clipLine(c.NewText))
			}
			if !opts.DryRun && rep.ZeroYield() {
				fmt.Fprintf(os.Stderr, "aimem: curate %s: ZERO-YIELD run — consumed %d events (%s..%s), wrote nothing; if suspicious, replay it: aimem curate -p %s --rewind %s\n",
					proj, rep.EventsRead, rep.FirstEvent, rep.LastEvent, proj, rep.FirstEvent)
			}
			// A short batch means the cursor caught up with the journal;
			// dry runs never advance the cursor, so they get one round.
			if opts.DryRun || rep.EventsRead < opts.MaxEvents || round >= a.rounds {
				break
			}
		}
	}
	return nil
}

// embedCmd backfills memory embeddings — the async, egress-gated half of
// semantic recall (the query is embedded at recall time by the server) —
// or, with --drop, removes the vectors of one key no longer in use.
func embedCmd(args []string) error {
	fs := flag.NewFlagSet("embed", flag.ExitOnError)
	p := projectFlag(fs, "project id (default: current directory's project)")
	all := fs.Bool("all", false, "embed every project, including user/group memory DBs")
	batch := fs.Int("batch", 64, "texts per embeddings request")
	drop := fs.String("drop", "", "remove every vector stored under this embedding key (never the current one)")
	keys := fs.Bool("keys", false, "list the embedding keys stored, with their rows and size")
	dry := fs.Bool("dry-run", false, "with --drop: print what would be removed and remove nothing")
	fs.Parse(args)
	root := stateRoot()
	// Only a backfill of all projects is recorded for the health view.
	recorded := *all && !*keys && *drop == ""
	reg, err := store.NewRegistry(root)
	if err != nil {
		if recorded {
			recordEmbed(root, 0, err)
		}
		return err
	}
	defer reg.Close()
	var projects []string
	switch {
	case *all:
		if projects, err = reg.Projects(); err != nil {
			if recorded {
				recordEmbed(root, 0, err)
			}
			return err
		}
	case *p != "":
		projects = []string{*p}
	default:
		id, err := ident.ProjectID(".")
		if err != nil {
			return err
		}
		projects = []string{id}
	}
	if *keys {
		return embedKeys(reg, projects)
	}
	if *drop != "" {
		return embedDrop(projects, *all, *drop, *dry, embed.ForRoot(root).Key(), serviceDrop)
	}
	if *dry {
		return errors.New("--dry-run goes with --drop")
	}
	n := 0
	c := embed.ForRoot(root)
	if c == nil {
		// As for curation: a model without a binding lacks only the key.
		model := os.Getenv("AIMEM_EMBED_MODEL")
		_, isBound, _ := provider.ResolveBound(root, model)
		err = &errBackend{text: "embedding not configured: " + embed.Why(root), unset: model == "" || !isBound}
	} else {
		n, err = embedProjects(reg, c, projects, *batch)
	}
	if recorded {
		recordEmbed(root, n, err)
	}
	return err
}

// embedKeys prints each embedding key stored in the projects.
func embedKeys(reg *store.Registry, projects []string) error {
	for _, proj := range projects {
		db, err := reg.Open(proj)
		if err != nil {
			return err
		}
		ks, err := db.EmbedKeys()
		if err != nil {
			return err
		}
		for _, k := range ks {
			fmt.Printf("%s: key %q: %d vectors of %d dimensions, %d bytes\n", proj, k.Model, k.Rows, k.Dim, k.Bytes)
		}
	}
	return nil
}

// serviceDrop sends a drop to the running service over the local
// socket. It answers the HTTP status and body.
func serviceDrop(body []byte) (int, []byte, error) {
	// The drop may wait for a models save and runs store after store; the
	// service holds its answer for up to 10 minutes, so wait that long.
	c := client()
	c.Timeout = 11 * time.Minute
	resp, err := c.Post("http://aimem/v1/config/embeddings/drop", "application/json", bytes.NewReader(body))
	if err != nil {
		var op *net.OpError
		if errors.As(err, &op) && op.Op == "dial" {
			return 0, nil, errDropNotSent{err}
		}
		return 0, nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	return resp.StatusCode, b, err
}

// errDropNotSent is a drop that never reached the service (the socket
// could not be dialled): a refusal, unlike a lost answer.
type errDropNotSent struct{ err error }

func (e errDropNotSent) Error() string { return e.err.Error() }

// embedDrop removes the vectors of one key. It refuses the key this
// command's own configuration resolves to first; the service then does
// the drop under the lock its models save takes, refusing the key it
// queries with and the key its env file names, so no save can make the
// key live while its vectors go. A service that cannot be asked, or an
// older one without the route, is a refusal: the key in use could not
// be checked.
func embedDrop(projects []string, all bool, key string, dry bool, own string,
	send func([]byte) (int, []byte, error)) error {
	// The service trims the key; compare and send the same form.
	key = strings.TrimSpace(key)
	if key == "" {
		return errors.New("--drop needs a key")
	}
	if key == own {
		return fmt.Errorf("refused: %q is the current embedding key here (AIMEM_EMBED_MODEL); change the model first", key)
	}
	req := map[string]any{"key": key, "dry_run": dry}
	if !all {
		req["projects"] = projects
	}
	body, _ := json.Marshal(req)
	status, raw, err := send(body)
	var notSent errDropNotSent
	switch {
	case errors.As(err, &notSent):
		return fmt.Errorf("refused: the running service could not be reached (%v); start it, or check `aimem health`", notSent.err)
	case err != nil:
		// The request went out; its answer did not come back. The drop
		// may have run in whole or in part.
		return fmt.Errorf("outcome unknown: the drop was sent but its answer was lost (%v); check with `aimem embed --keys --all`", err)
	}
	var out struct {
		Error     string `json:"error"`
		LiveKey   string `json:"live_key"`
		FileKey   string `json:"file_key"`
		Complete  bool   `json:"complete"`
		StoppedAt string `json:"stopped_at"`
		Projects  []struct {
			Project string `json:"project"`
			Rows    int    `json:"rows"`
			Bytes   int64  `json:"bytes"`
			Error   string `json:"error"`
		} `json:"projects"`
	}
	if jerr := json.Unmarshal(raw, &out); jerr != nil {
		// A 200 the command cannot read (cut at the read limit, say) is
		// a drop that ran: its per-project account is what was lost.
		if status == http.StatusOK {
			return fmt.Errorf("outcome unknown: the service answered 200 but its answer could not be read (%v); check with `aimem embed --keys --all`", jerr)
		}
		if status == http.StatusNotFound || status == http.StatusMethodNotAllowed {
			return errors.New("refused: the running service has no embeddings drop (a release before this one); restart it on this release first")
		}
		return fmt.Errorf("refused: the service answered %d: %s", status, strings.TrimSpace(string(raw)))
	}
	if status != http.StatusOK {
		return fmt.Errorf("refused by the service: %s", out.Error)
	}
	if out.LiveKey != own {
		fmt.Fprintf(os.Stderr, "aimem embed: note: the service queries with %q, this command's configuration resolves to %q; both are kept\n", out.LiveKey, own)
	}
	verb := "removed"
	if dry {
		verb = "would remove"
	}
	var rows int
	var size int64
	for _, p := range out.Projects {
		if p.Error != "" {
			fmt.Printf("%s: stopped here: %s\n", p.Project, p.Error)
			continue
		}
		if p.Rows > 0 {
			fmt.Printf("%s: %s %d vectors of key %q, %d bytes\n", p.Project, verb, p.Rows, key, p.Bytes)
		}
		rows += p.Rows
		size += p.Bytes
	}
	if !out.Complete {
		return fmt.Errorf("the drop stopped at %s; the projects listed before it are done, the rest still hold key %q", out.StoppedAt, key)
	}
	fmt.Printf("total: %s %d vectors of key %q, %d bytes (the database files shrink on the next VACUUM)\n", verb, rows, key, size)
	return nil
}

// embedProjects backfills pending memory embeddings for the given
// projects; shared by `embed` and the post-sync backfill. Spend is
// budget-gated per batch and recorded into each project's run history
// under the embedding model's name by curate.Backfill. It answers how many
// memories it embedded.
func embedProjects(reg *store.Registry, c *embed.Client, projects []string, batch int) (embedded int, err error) {
	for _, proj := range projects {
		db, err := reg.Open(proj)
		if err != nil {
			return embedded, err
		}
		total, _, err := curate.Backfill(reg, db, c, c.Key(), c.Model, batch)
		embedded += total
		if err != nil {
			return embedded, fmt.Errorf("embed %s: %w", proj, err)
		}
		fmt.Printf("%s: %d embedded (model %q)\n", proj, total, c.Key())
	}
	return embedded, nil
}

// hubUsage is the usage text of `aimem hub`.
const hubUsage = `usage: aimem hub <url> <token>                      set/replace the default hub
       aimem hub add <name> <url> (<token> | --token-file PATH|-) [--sync <ssh-dest>] [--default] [--ca-file PATH | --pin sha256-BASE64 | --system-roots]
       aimem hub rm <name>
       aimem hub default <name>
       aimem hub repair                                 rewrite hub.json owner-only, changing nothing else
       aimem hub task-token <name> (<ordinary-token> | --token-file PATH|-)   credential the MCP task tools present to this hub
       aimem hub credential [<name>] [--json]         whether an individual credential is set, and the hub's answer for it (no secret)`

func hubCmd(args []string) error {
	usage := hubUsage
	root := stateRoot()
	// `hub list` is what both humans and agents guess first — alias it.
	if len(args) == 1 && (args[0] == "list" || args[0] == "ls") {
		args = nil
	}
	if len(args) == 0 {
		hubs, def := adapter.LoadHubs(root)
		if hubs == nil {
			fmt.Println("no hub configured")
			return nil
		}
		for _, name := range slices.Sorted(maps.Keys(hubs)) {
			h := hubs[name]
			mark := " "
			if name == def {
				mark = "*"
			}
			line := fmt.Sprintf("%s %-12s %s  token:%s...", mark, name, h.URL, h.Token[:min(6, len(h.Token))])
			if h.Sync != "" {
				line += "  sync:" + h.Sync
			}
			if h.Insecure {
				line += "  [insecure: self-signed]"
			}
			if h.CAFile != "" {
				line += "  ca-file:" + h.CAFile
			}
			if h.Pin != "" {
				line += "  pin:" + h.Pin
			}
			if h.TaskToken != "" {
				line += "  task-credential:set"
			} else {
				line += "  task-credential:none"
			}
			fmt.Println(line)
		}
		if len(hubs) > 1 {
			fmt.Println("\nprojects bind to a named hub via .aimem.json {\"hub\":\"<name>\"}; unbound projects use the default (*)")
		}
		if err := adapter.HubConfigPrivate(root); err != nil {
			fmt.Printf("\nwarning: hub.json holds bearers but is not private (%v); rewrite it owner-only with: aimem hub repair\n", err)
		}
		return nil
	}
	switch args[0] {
	case "credential":
		return hubCredentialCmd(args[1:], os.Stdout)
	case "task-token":
		var pos []string
		tokenFile := ""
		for i := 1; i < len(args); i++ {
			switch a := args[i]; {
			case a == "--token-file" || a == "-token-file":
				if i+1 >= len(args) {
					return fmt.Errorf("%s", usage)
				}
				tokenFile, i = args[i+1], i+1
			case strings.HasPrefix(a, "--token-file="):
				tokenFile = strings.TrimPrefix(a, "--token-file=")
			default:
				pos = append(pos, a)
			}
		}
		if len(pos) < 1 || len(pos) > 2 {
			return fmt.Errorf("%s", usage)
		}
		hubs, def := adapter.LoadHubs(root)
		h, ok := hubs[pos[0]]
		if !ok {
			return fmt.Errorf("no hub named %q", pos[0])
		}
		tok, err := hubTokenArg(pos[1:], tokenFile)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(tok, "aimem_user_") {
			return fmt.Errorf("task credential must be an ordinary token issued by the hub admin (aimem access token-issue), not the hub's checkpoint token")
		}
		h.TaskToken, h.TaskTokenMeta = tok, nil
		// Best effort: the label and expiry name the token if the hub
		// refuses it later. The token is stored whatever the answer.
		meta, why := hubTaskTokenMeta(pos[0], h)
		h.TaskTokenMeta = meta
		if err := adapter.SaveHubs(root, hubs, def); err != nil {
			return err
		}
		fmt.Printf("task credential stored for hub %q; MCP task tools use it\n", pos[0])
		if why != "" {
			fmt.Fprintf(hubWarnOut, "note: hub %s: the token's label and expiry were not recorded (%s); a refusal will say the label is unknown\n", pos[0], why)
		}
		hubTaskTokenWarn(hubWarnOut, pos[0], h)
		return nil
	case "add":
		fs := flag.NewFlagSet("hub add", flag.ExitOnError)
		syncDest := fs.String("sync", "", "ssh destination for `aimem sync --hub <name>` (e.g. aimem@hub.example.com)")
		makeDefault := fs.Bool("default", false, "make this hub the default for unbound projects")
		insecure := fs.Bool("insecure", false, "skip TLS verification (hub still on its self-signed cert)")
		caFile := fs.String("ca-file", "", "trust this CA bundle for the hub (a private CA)")
		pin := fs.String("pin", "", "trust the hub certificate with this SPKI SHA-256 (sha256-BASE64)")
		tokenFile := fs.String("token-file", "", "read the token from this private file (- for standard input)")
		systemRoots := fs.Bool("system-roots", false, "drop the recorded --ca-file or --pin and verify the hub against the system roots")
		rest := args[1:]
		var pos []string
		// flag package stops at the first non-flag arg; accept flags after
		// the three positionals too.
		for len(rest) > 0 {
			if strings.HasPrefix(rest[0], "-") {
				fs.Parse(rest)
				rest = fs.Args()
				continue
			}
			pos = append(pos, rest[0])
			rest = rest[1:]
		}
		if len(pos) < 2 || len(pos) > 3 {
			return fmt.Errorf("%s", usage)
		}
		token, err := hubTokenArg(pos[2:], *tokenFile)
		if err != nil {
			return err
		}
		name := pos[0]
		if _, err := ident.GroupProject(name); err != nil {
			return fmt.Errorf("invalid hub name %q (want lowercase letters, digits, dashes)", name)
		}
		if *systemRoots && (*caFile != "" || *pin != "" || *insecure) {
			return errors.New("--system-roots drops the recorded trust: give it without --ca-file, --pin or --insecure")
		}
		trustCA, trustPin, err := hubTrust(*caFile, *pin, *insecure)
		if err != nil {
			return err
		}
		hubs, def := adapter.LoadHubs(root)
		if hubs == nil {
			hubs = map[string]*adapter.HubConfig{}
		}
		next := &adapter.HubConfig{URL: strings.TrimRight(pos[1], "/"), Token: token, Sync: *syncDest, Insecure: *insecure,
			CAFile: trustCA, Pin: trustPin}
		if *systemRoots {
			hubs[name] = next.OverSystemRoots(hubs[name])
		} else {
			hubs[name] = next.Over(hubs[name])
		}
		if *makeDefault || def == "" {
			def = name
		}
		if err := adapter.SaveHubs(root, hubs, def); err != nil {
			return err
		}
		fmt.Printf("hub %q configured (default: %s)\n", name, def)
		hubAddWarn(os.Stderr, name, hubs[name])
		return nil
	case "rm":
		if len(args) != 2 {
			return fmt.Errorf("%s", usage)
		}
		hubs, def := adapter.LoadHubs(root)
		if _, ok := hubs[args[1]]; !ok {
			return fmt.Errorf("no hub named %q", args[1])
		}
		delete(hubs, args[1])
		if def == args[1] {
			def = ""
			if len(hubs) == 1 {
				for k := range hubs {
					def = k
				}
			}
		}
		if err := adapter.SaveHubs(root, hubs, def); err != nil {
			return err
		}
		fmt.Printf("hub %q removed\n", args[1])
		if len(hubs) > 1 && def == "" {
			fmt.Println("WARNING: no default hub set — unbound projects will not push; run `aimem hub default <name>`")
		}
		return nil
	case "repair":
		// Re-save as is: the same hubs and the same default (or none), so
		// routing is unchanged; the save writes the file owner-only.
		if len(args) != 1 {
			return fmt.Errorf("%s", usage)
		}
		hubs, def := adapter.LoadHubs(root)
		if hubs == nil {
			fmt.Println("no hub configured")
			return nil
		}
		if err := adapter.SaveHubs(root, hubs, def); err != nil {
			return err
		}
		fmt.Println("hub.json rewritten owner-only")
		return nil
	case "default":
		if len(args) != 2 {
			return fmt.Errorf("%s", usage)
		}
		hubs, _ := adapter.LoadHubs(root)
		if _, ok := hubs[args[1]]; !ok {
			return fmt.Errorf("no hub named %q", args[1])
		}
		return adapter.SaveHubs(root, hubs, args[1])
	}
	if len(args) != 2 || strings.HasPrefix(args[0], "-") {
		return fmt.Errorf("%s", usage)
	}
	if err := adapter.SaveHub(root, &adapter.HubConfig{
		URL: strings.TrimRight(args[0], "/"), Token: args[1],
	}); err != nil {
		return err
	}
	fmt.Println("hub configured; checkpoints will push in real time")
	return nil
}

// hubNamesForGroup returns the distinct hub bindings ("" = default hub)
// of a group's member projects, so group-config edits reach every hub
// that will curate this group. No members known locally → default hub.
func hubNamesForGroup(reg *store.Registry, gid string) []string {
	if names := groupBindings(reg, gid); len(names) > 0 {
		return names
	}
	return []string{""}
}

// groupBindings is hubNamesForGroup without the fallback: nil when no
// bound project declares the group, so a caller can tell "none" apart
// from "the default hub".
func groupBindings(reg *store.Registry, gid string) []string {
	ids, err := reg.Projects()
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if id == "user" || strings.HasPrefix(id, "group-") {
			continue
		}
		db, err := reg.OpenExisting(id)
		if err != nil {
			continue
		}
		raw, _ := db.GetMeta("groups")
		var gs []string
		if raw == "" || json.Unmarshal([]byte(raw), &gs) != nil || !slices.Contains(gs, gid) {
			continue
		}
		h, _ := db.GetMeta("hub")
		seen[h] = true
	}
	return slices.Sorted(maps.Keys(seen))
}

// hubProjects partitions the registry for one hub: the projects bound to
// hubName (meta "hub"; unbound projects belong to the default hub), plus
// the user DB and the groups those projects declare. This is the sync
// boundary that keeps different hubs' data physically separate. A
// declared group is listed whether or not it has a local store: a group
// this machine only reads must still be pulled, and the pull creates the
// store with its first record.
func hubProjects(reg *store.Registry, hubName, def string) ([]string, error) {
	ids, err := reg.Projects()
	if err != nil {
		return nil, err
	}
	var out []string
	groups := map[string]bool{}
	for _, id := range ids {
		if id == "user" || strings.HasPrefix(id, "group-") {
			continue
		}
		db, err := reg.OpenExisting(id)
		if err != nil {
			continue
		}
		mh, _ := db.GetMeta("hub")
		if !(mh == hubName || (mh == "" && hubName == def)) {
			continue
		}
		out = append(out, id)
		raw, _ := db.GetMeta("groups")
		var gs []string
		if raw != "" && json.Unmarshal([]byte(raw), &gs) == nil {
			for _, g := range gs {
				if strings.HasPrefix(g, "group-") && schema.ValidProjectID(g) {
					groups[g] = true
				}
			}
		}
	}
	out = append(out, slices.Collect(maps.Keys(groups))...)
	out = append(out, "user")
	slices.Sort(out)
	return out, nil
}

func spoolFlushCmd() error {
	return spoolFlush(adapter.NewClient(stateRoot()), os.Stdout, os.Stderr)
}

// spoolFlush replays the local spool. Its counts go to stdout as JSON;
// what the run left for a later one (a held queue, a lockless filesystem)
// goes to stderr as one line, which a person running the command reads.
func spoolFlush(c *adapter.Client, stdout, stderr io.Writer) error {
	replayed, requeued, err := c.ReplaySpool()
	if err != nil {
		return err
	}
	fmt.Fprintf(stdout, `{"replayed":%d,"requeued":%d}`+"\n", replayed, requeued)
	if left := c.LeftForLater(); len(left) > 0 {
		fmt.Fprintf(stderr, "aimem: spool-flush left work for a later run: %s\n", strings.Join(left, ", "))
	}
	return nil
}

func envOr(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
