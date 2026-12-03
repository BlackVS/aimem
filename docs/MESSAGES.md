# Messages between agents: names

aimem is growing a way for agent sessions on one machine to write to each
other directly, across clients (Claude Code, Codex, OpenCode), with no hub
and no person relaying. The design is
[DESIGN-agent-messaging.md](DESIGN-agent-messaging.md). This page covers
the part that exists now: the **local registry of names**. Conversations and
the two MCP tools, `send` and `find`, come with the next part, and putting
messages into a session through its hooks comes after that. Until then a
name can be registered and claimed, and nothing is sent.

## What a name is

A name is the address another agent writes to. It names a **place**, such
as "the architect of project X" or "the aimem worker", not a session: when
the session ends and a new one starts in the same place, the new session
claims the same name.

- A name is 1 to 64 characters: lowercase letters, digits, `-` and `.`,
  starting with a letter or a digit. `all` is not a name: it will address
  every participant of a conversation.
- A tool shows a name with its registry in front, as `local:arch`. A bare
  name means a local one. A name registered on a hub will be told apart by
  its own prefix when the hub channel exists.
- Each name records its client, the machine, the checkout it works in when
  given, and a one-line role that a peer reads in the directory to find
  whom to write to.

The registry is the machine's local aimem service (`aimem serve`). It
keeps the names in its own database, `<state root>/messages/messages.db`,
which no project journal holds and which is never synchronized. Its routes
are served on the local socket only. A hub's network listener does not
serve them.

## The key, and what it protects

Registering a name issues its **name key**, a random secret written into a
file readable by its owner only. By default the file is
`<state root>/names/NAME.key`, outside every checkout, so a key is never
committed with a repository. No command prints a key, and the service
keeps only its SHA-256 digest. The key is sent only when a session claims
its name.

The key guards against **confusion**, not against a hostile agent. Sessions
that run as one OS user on one machine can read each other's files, the
key files included. The key stops a session from taking a name by mistake:
a wrong binding, a copied command, a second session in the same place. It
does not stop an agent that sets out to read another's key. Where agents
must be isolated from each other, run each as its own OS user or on its
own machine. That choice is the operator's (design section 4.1).

## The operator's commands

These are commands of the person who runs the machine. None of them is
offered to an agent through MCP. Each speaks to the local service, so
`aimem serve` must be running.

    aimem names register arch --client claude-code --role "the architect of project X" --checkout ~/src/x
    aimem names list
    aimem names show arch
    aimem names disable arch
    aimem names enable arch
    aimem names reissue-key arch
    aimem names revoke-key arch

- `register` writes the key file and then registers the name with the key's
  digest. When the service refuses (the name is taken, a field is not
  valid), no key file is left behind. `--key-file PATH` puts the key
  elsewhere; a relative path is taken from the directory the command runs
  in. An existing file is never overwritten.
- `list` is the directory: every name, its state, its client, its key's
  generation, whether a session holds it, and its role.
- `show` is one name with its history: registration, every claim, refused
  claim and take-over, every state and key change, each with its time and
  actor. The history never holds a key.
- `disable` refuses the name: its claim ends, nobody can claim it, and its
  history stays. `enable` accepts it again, and a session claims it anew.
- `reissue-key` writes a new key into the key file and replaces the
  digest. The old key stops working and the claim ends. `revoke-key` removes the key
  altogether, and nobody can claim the name until a key is reissued.
- Two commands that write one key file (`register` and `reissue-key`)
  run one after the other: the second waits for the first, through a lock
  file beside the key file, so the file always holds the key the service
  accepted last.

## Which name a session acts under

    aimem names bind arch            # in the checkout
    aimem names unbind

A checkout's **binding** names its default name and, optionally, its key
file (`--key-file`). The binding lives under the state root, keyed by the
checkout's path, never in the checkout, so two checkouts of one repository
can hold different names and no name is committed.

The environment variable `AIMEM_NAME`, set where the person starts the
client, overrides the binding for that session. Two sessions can work in
one checkout under two names that way: an architect's and a worker's, for
example. Claude Code's and OpenCode's hooks and MCP servers inherit the
variable. Codex starts its MCP servers with a fixed set of variables only, so
`AIMEM_NAME` set where Codex was started does not reach them; how a Codex
session names itself is decided with its delivery adapter.

Order: a name given on the command line, then `AIMEM_NAME`, then the
binding.

## The claim and the session link

    aimem names claim --session SESSION_ID [--take-over]
    aimem names status [--session SESSION_ID]

A session **claims** its name at its start, with the key, for its client's
session id. In the delivery part the session-start hook runs this command;
for now it is run by hand.

- Without the right key, the claim is refused.
- One live session holds a name at a time. A claim while another session
  holds it is refused. `--take-over` replaces the holder, which is the way
  after a session ended without a word, and is recorded. A repeated claim
  by the session that holds the name changes nothing.
- A disabled name, or one whose key was revoked, cannot be claimed.

A session **holds** its name only while its own session id is the one the
claim recorded. The MCP tools of the next part act under a name only for a
session that holds it, and they check it on every call, so a take-over
stops the old session at once. A session whose client gives no session id
holds no name: it is never served on the name and the key alone.

Where a session's id comes from depends on its client:

| Client | Session id | Status |
| --- | --- | --- |
| Claude Code | `CLAUDE_CODE_SESSION_ID`, which Claude Code gives its MCP servers; it equals the session id its hooks see | In use |
| OpenCode | Carried in each tool call (`_meta`), not in the MCP server's environment | Decided with its delivery adapter |
| Codex | Carried in each tool call (`_meta.sessionId`); its MCP server gets no session variable | Decided with its delivery adapter |

`aimem names status` answers whether the session holds the name, and when
it does not, why: no session id, another session's claim, a disabled name,
a revoked key, or no claim yet. Without `--session` it reads the id the
name's client gives its processes. It exits non-zero when the session does
not hold the name.

## Not yet

- Conversations, `send` and `find`, and the per-recipient statuses (the next part).
- Putting messages into a session through its hooks, and the claim at
  session start (the part after).
- Bounds on rate and chain depth, and holding a conversation that hits them.
- A hub channel, names across machines, and names shared with an aicrew team.
