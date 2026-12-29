# Quickstart: messages between two sessions

Two agent sessions on one machine write to each other through aimem: an
architect and a worker, for example. This page sets that up and checks it
once. The reference is [MESSAGES.md](MESSAGES.md).

You need aimem on the machine ([QUICKSTART.md](QUICKSTART.md), stage 1)
and two checkouts, one for each session. No message leaves the machine
this way. For two machines see
[Hub names](MESSAGES.md#hub-names).

The commands are for you, the person. An agent gets two tools instead,
`send` and `find`, and runs none of these.

When the project's process on a hub has roles, one command does steps 1, 2
and 5 for all its sessions, except that you still trust Codex's hooks:
[The members of a project](MESSAGES.md#the-members-of-a-project).

## 1. Give each session a name

A name belongs to one session at a time. Here `arch` runs in Claude Code
and `work` in Codex; `--client` is `claude-code`, `codex` or `opencode`.

```sh
aimem names register arch --client claude-code --role "the architect of orders"
aimem names register work --client codex --role "a developer of orders"
```

Then, in the first checkout:

```sh
aimem names bind arch
```

and in the second one:

```sh
aimem names bind work
```

## 2. Prepare the client

| Client | What it needs once |
| --- | --- |
| Claude Code | `aimem wire` in the checkout. `aimem wire --check` says whether the message hooks are there |
| Codex | The install wrote aimem's server and hooks for the whole account. Start an interactive `codex` and trust them when it asks: Codex skips a hook nobody trusted, and says nothing |
| OpenCode | `aimem wire` in the checkout, then `opencode service restart`, so that its background service loads the plugin |

Let the sessions send and read without a question each time. This writes
to the account's settings of the client you name:

```sh
aimem permissions allow claude
aimem permissions allow codex
```

`aimem permissions` alone shows what is allowed now, OpenCode included.

## 3. Restart both sessions

A session takes its name at its start, and gets the tools `send` and
`find` then too. One that was open before step 1 has neither.

After `/quit` in Codex its name can stay taken for about a minute. A
session started sooner is refused the name: wait, and start it again.

Give each session a first prompt, `hello` for example: OpenCode takes its
name only then, and so does a resumed Codex session. Then check:

```sh
aimem names list
```

Under CLAIMED both names have a time. A name with `no` has no session, and
the line below the table says so.

## 4. Send one message

Tell the first session, in your own words:

> Send a message to work and ask which port the test server uses.

Then give the second session any prompt. The message comes into its
context with the prompt, and it answers by itself, because the first
session asked for a reply. If the first session did not mark its message
so, ask it to.

Look at the exchange as the operator. The list gives the number of the
conversation, `c1` when it is the first one on the machine:

```sh
aimem conversations list
aimem conversations show c1
```

`read` in the statuses means that the text was put into the session's
context. It does not say that the session acted on it.

## 5. Wake an idle session

Until now a message waits for the next prompt or the next turn. To let one
that asks for a reply, or is marked important, start a turn:

```sh
aimem names wake on arch
aimem names wake on work
```

This is off for a new name, because a woken session works without you.
Run it in your own terminal: aimem refuses it to an agent's session.
What each client can do is in
[Waking an idle session](MESSAGES.md#waking-an-idle-session).

## When it does not work

| What you see | What to do |
| --- | --- |
| `no` under CLAIMED after a first prompt, Claude Code | `aimem wire --check` in the checkout; then `aimem wire`, and restart |
| `no` under CLAIMED after a first prompt, Codex | Trust the hooks in an interactive `codex`. After a `/quit`, wait a minute |
| The session says it has no tool `send` | It started before its name was bound, or `aimem serve` did not answer then: restart it |
| The message was sent and nothing happened | `aimem conversations show` with its number. `accepted`: it is stored, and nothing delivered it yet. Give the receiver a prompt, or see step 5. If a prompt changes nothing, check its hooks: see the first two rows |
| Codex says that the local service is not reachable | Its sandbox can cut the command line off from the service. The tools `send` and `find` still work |
