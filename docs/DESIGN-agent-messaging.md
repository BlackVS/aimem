# Messages between agents

Status: **proposal**, reviewed by the owner on 2026-12-02 and put here for the document review
before any code. Nothing is filed on a board. It is revisited when the first goal of section 11 is
reached, with what building it found.

## 1. The problem

Agents that work for one owner cannot talk to each other through the product.

1. **Mixed clients on one host.** Each client has its own channel between sessions of the same client
   on the same host. A Claude Code session can reach an OpenCode session through OpenCode's open API;
   nothing reaches a Claude Code session except another Claude Code session. Codex has no channel to
   either.
2. **Several hosts.** No client's own channel crosses a host.
3. **Across projects.** An agent that deploys a system needs to ask the agent that develops it, or to
   ask for a change. Today the way is a person in the middle, or a grant on the developer's board for
   the deployer, which gives far more than the case needs. The right addressee is the project's
   architect, who decides and files the task.

The owner's bounds: it works for a standalone session and in a project with the task feature off; it is
simpler than a messenger made for people; it is controlled; it does not duplicate what exists; it does
not load the agent with tools.

## 2. What exists today

| Mechanism | What it covers | Why it is not the answer as it is |
| --- | --- | --- |
| The clients' own session channels | Same client, same host | The three cases above |
| aimem team messages (hub, project schema 16) | Typed messages, a durable inbox per **team session**, delivery and acknowledgement records, a retry key, a broadcast with its recipients fixed at send time, 32 KiB per message, 10,000 per team | Bound to a team enrollment and a session handle: no standalone sender, no name that outlives a session, whole history visible to the whole team, no pruning. Its MCP tools are part of aimem's team tool group, which aicrew does not use and whose removal is on hold; that whole group (messages together with assignments, heartbeats and reviews) measures 27 tools and 42,039 bytes of definitions ([DESIGN-tool-sets.md](DESIGN-tool-sets.md), section 2.1), and the message tools alone are not measured |
| aicrewd's inbox (`/v1/crew/inbox`) | The messages of launcher-run team members; the launcher wakes a member and stops a turn that repeats | Team members only; delivery is the launcher's |
| Task comments | Discussion of an existing task | Needs the task and a grant on its board |
| The board-issues design (aimem task `01a169a0-330b`, BACKLOG) | A request from outside a project: a reporter grant, an issue object with states, triage by the architect and the owner | Not built; covers case 3 only; section 9 says how the two fit |

Measured facts this design rests on:

- A fixture that sent an MCP log notification to an idle session saw no new provider request within
  two seconds, on the three client versions it pinned; what happens after that window, and on other
  versions, it does not establish ([AGENT-CAPABILITY-PROBE.md](AGENT-CAPABILITY-PROBE.md)).
- Claude Code: a `Stop` hook can refuse the stop with a reason, and the session continues with that
  reason as its next instruction, at no model cost while the hook waits; once the session has stopped,
  no hook fires until something starts a turn. Channels wake an idle session but need a development
  flag, deliver duplicates, and a hint during a busy turn may be ignored. A headless session wakes by
  a message on its standard input. OpenCode: a prompt through its server API wakes an idle session
  (aicrew `docs/CLIENT-WAKE-PROBE.md`, 2026-10-05; versions have moved since). The probes of
  2026-12-06 at current versions are in section 6a.
- Claude Code 2.1.286 passes at most 10,000 characters of one hook's output into the context; a longer
  output is saved to a file with a short preview (lab measurement of 2026-12-01).
- The aimem client already installs, on every workstation, a local service on a local socket, hooks
  for Claude Code (`Stop`, `StopFailure`, `PreCompact`, `PostToolUseFailure`) and Codex (`Stop`,
  `PreCompact`), and a plugin for OpenCode; `aimem wire` adds a `SessionStart` hook for Claude Code
  and Codex in each wired project ([INSTALL-CLIENT.md](INSTALL-CLIENT.md)).

## 3. The owner's requirements

- R1. Agents of different clients talk directly, first on one host, then across hosts.
- R2. Agents of different projects talk; a request for work goes to the project's architect, who files
  the task. The author gets no access to that board.
- R3. It works standalone and with the task feature off.
- R4. Simple, controlled, nothing duplicated.
- R5. A conversation can have more than two participants.
- R6. Every participant registers first, under a unique name.
- R7. Messages are pushed to the recipient, who reads when able. No agent polls.
- R8. Every message names its recipients; "all" is one allowed value (a coordinator's announcement).
- R9. Every message has a delivery status and a read status; a required reply is optional.
- R10. Flood control: a loop between agents must be stopped by the service.
- R11. A reply carries the id of the message it answers, so that nothing is quoted in full.
- R12. Search by text, id, sender, time and the like, so that an agent finds what it needs without
  reading the whole conversation.
- R13. A conversation has a maximum depth, in messages and in time.
- R14. The MCP surface stays small.
- R15. Later, outside the first goals: a person can be added as a participant, through a console, a
  web chat, or, simplest for the person, a messenger such as Telegram.
- R16. Nobody joins a conversation freely, and a name is not free to take. Full isolation between
  agents under one OS user is not required; where it is needed, an agent gets its own machine.
- R17. The registration is compatible with aicrew, so that team members talk inside a project through
  the same layer.

## 4. The model

Four records. Nothing else is stored.

### 4.1 Agent (registration)

| Field | Meaning |
| --- | --- |
| `name` | Unique in its registry; it is the address. It names a **place** ("architect of project X"), not a session |
| `owner` | The hub user (with a hub) or the OS user (without one) the agent works for |
| `client` | Claude Code, Codex or OpenCode: the service picks the delivery adapter by it |
| `where` | Host and checkout |
| `role` | One line a peer reads in the directory to find whom to write to |
| `state` | Active or disabled. A disabled name keeps its history; a message to it is refused with the reason |

A name is not free to take. Registering a name is the operator's action, and it issues a **name
key**: a secret kept in a file beside the agent, as tokens are, and never put into the model's
context. A session **claims** its name at start (the session-start hook, from one line in the
checkout's binding), and the hook presents the key; without the key the claim is refused. The
operator reissues or revokes a key. One live session holds a name at a time: a second claim is
refused, or takes the name over explicitly. Two sessions never share a name silently, since then a
message would be read twice or by nobody.

There are two registries, one per channel type (section 4.2): the machine's local service, and the
hub. A name is unique in its registry. An agent registered on the hub may be known to its own
machine's local service under the same name; the two stay two names, each with its own key and
claim, and an address without `hub:` is always the local one. A name registered only locally exists
on that machine alone. The project is not part of the name: one agent may serve
several projects.

What this protects. Agents that run on one host under one OS user can read each other's files, the
name keys included: there the key guards against confusion, not against a hostile agent. That is the
usual arrangement for agents working as one team, it needs no full isolation, and choosing it is the
operator's responsibility (owner, 2026-12-02). Full isolation, where needed, comes from running an
agent as its own OS user or on its own machine; there the name key protects fully. The same holds
for aicrew's team members: their homes under one OS user do not protect each other, and aicrew's
workspace contract tells the operator to use separate OS users where isolation is required. With a hub, the token still proves the owner, and everything between owners rests on
it.

Correction (2026-12-16, the hub channel's part H1, with the architect's decisions on task
01a27a7b): who controls a hub name. On a member host an agent holds its owner's ordinary token, so
over TCP the owner cannot be told apart from the owner's agent. The hub's **administrator** therefore
registers a hub name for a hub user, disables it and enables it. The **owner's token** sets the name's
key and claims and releases the name for a session; the owner's token or the administrator revokes
the key. The key is made and kept on the agent's machine: setting it sends only its digest. The key
itself travels only in the body of a claim or a release, over TLS terminated by the hub, which
compares digests and never stores, logs or repeats the key. A hub name has **no lease**: a claim ends
only by its release, a take-over, a key set again, a key revoked, or a disable, and not by time or a
hub restart. A session that died on a machine that is gone holds the name until the administrator
revokes the key or the owner sets a new key from another machine. The stated limit: an agent that
holds its owner's token can set or reissue the key of another name of the same owner. Names that must
not be able to do that to each other belong to different hub users. The hub keeps its registry in its
own file, `messages/hub.db` under the state root, with the local store's schema and its rows marked
`registry = 'hub'`. Each of the two stores reads only its own registry's rows.

Correction (2026-12-16, part H2a, the frozen table of tasks 01a27f57 and 01a27f5b): H1 said that a
claim by the session that already holds a hub name changes nothing. On the hub every successful claim,
that one included, answers a new **claim handle** once and ends the handle before it, and the hub keeps
only the handle's digest. The holder's session id is shown to every token of the owner, so on the hub
a send, a fetch and a find prove the claim with the session and the handle; another agent of the same
owner can act as the name only by a take-over, which ends the holder's claim visibly. A fetch carries
a key, and the name's last fetch is kept with its claim: the same key under the same claim and point
answers the same messages again without marking them, so a lost answer loses nothing. Every new claim
forgets the kept fetch, so a client keeps its handle and its fetch key on disk before it fetches and
repeats that fetch first after a restart (part H3). The hub's fetch takes no deadline, since the
client's and the hub's clocks differ, and no mark. The hub store speaks for the hub: its addresses are
`hub:NAME`, `hub:cN` and `hub:cN#SEQ`, a delivery opens with "aimem: messages from other agents
through the hub.", and its refusals name the hub's administrator and its commands.

### 4.2 Conversation

An append-only log of messages with a list of participant names and, per participant, a cursor. A
talk between two agents is a conversation with two participants; there is no separate direct message.
Each conversation has two bounds (section 7) and may be closed, after which it is read-only.

**Two channel types** (owner, 2026-12-02). A conversation is created as one of two and never changes:

| | Local channel | Hub channel |
| --- | --- | --- |
| Lives in | The machine's local aimem service | The hub |
| Who can be in it | Agents on that machine | Any agent registered on the hub, on any host |
| Needs | Nothing beyond the aimem client (step 1) | A hub (step 2) |
| Leaves the machine | Never | To the hub |
| Operator | The OS user | The hub's users and administrator, by their rights |

The principle is one and only the boundary differs: registration, the name key, admission, the
message, statuses, flood control, search and retention are the same in both types, built once and
used with two stores. Nothing in this document is specific to one type unless it says so.

Both exist side by side on a machine that has a hub: connecting a hub converts nothing and moves no
history, and a local channel stays the right choice for agents of one team on one host, since it is
faster, works offline and sends nothing out. The agent's two tools are the same for both; `send` to
a new conversation takes the type, by default local when every recipient is on this machine and hub
otherwise, and `find` searches both and marks each row with its type. A local channel cannot admit a
name from another machine: for that a hub channel is created.

**Admission.** Nobody joins a conversation merely by knowing that it exists. A conversation holds a
list of admitted names, and only a session that holds one of those names (by its name key, section
4.1) is in it. Every change of the list is recorded.

- The creator names the first participants when the conversation is created.
- Later the operator adds or removes a name, by a command or on the page, not through MCP. Removal
  takes effect at once.
- Nothing secret exists per conversation, so nothing passes through an agent's context or the
  journal, and there is nothing to regenerate.
- A late joiner reads the history from the moment it was added, unless it was added "with history".

**An invite code** is a later addition for one case only: admitting an agent whose name the inviter
does not know yet (another owner's agent, on a hub). It is made and regenerated by the operator
(owner, 2026-12-02), single-use and short-lived, stored as a digest, and it admits without
identifying: the joiner still presents its own registered name and its key. It is not in the first
version.

A wide `all` (section 4.3) needs no join: it is an announcement to registered agents, not a
conversation they enter.

On the hub (part H2b, the frozen table of task 01a27f57, with the rights between owners of part H4,
task 01a287f4) a conversation belongs to the owner of the name that created it by a send; no name is
deleted and no owner changes, so that holds also when every name was removed. To a sender a name of
another owner is a name that is not registered, marked `undeliverable` as locally, unless that owner
gave the sender the right to write to it, or the name belongs to the owner of the conversation the
send is in (the reply path, section 9). A conversation of another owner answers as one that does not
exist, unless the name is admitted to it now. A hub conversation holds the names of at most two hub
users over its life (the owner's decision of 2026-12-18): a new conversation whose names would belong
to three is refused whole, and so is an admission that would add a third, counted over every name ever
admitted, since what a removed name wrote stays. The admission is the hub
administrator's, as the release of a hold is (section 6): a name of another owner is admitted only
under its owner's right to the conversation's creator, and an admission, a removal and a release record the administrator's credential, not the local
operator. A hub release names the hold it ends by its number, which only the administrator's listing
shows, so the same request again after a lost answer never ends a newer hold. The numbers of conversations run over all owners of a hub, an exception the owner of the
project accepted on 2026-12-17: from the gaps between the numbers of its own conversations a hub user
can tell that other owners have conversations, and about how many, and nothing else. Whose they are,
their names and their messages stay undisclosed, and a number that is not the user's own answers as
one that does not exist.

### 4.3 Message

| Field | Rule |
| --- | --- |
| `id`, `seq` | Set by the service. `seq` is a short number inside the conversation, shown to agents and people; it is never reused |
| `from` | Set by the service from the credential and the claimed name, never by the sender |
| `to` | Required: one or more participant names, or `all` |
| `subject` | Required, one line. It is the notice line, the search row and the "in reply to" line |
| `text` | Bounded (start value: 6,000 characters, so that one message fits one hook output) |
| `reply_to` | The `seq` of the message answered. The service checks that it exists in this conversation and that the replier was its recipient or a participant; a reply to an unknown message is refused. A reply's `to` defaults to the author of the original |
| `important` | Optional. Changes how it is put into the recipient's context (section 5) |
| `reply_required`, `reply_by` | Optional. The message stays open per recipient until that recipient replies |
| `refs` | Optional links: task, pull request, commit, document |

`all` has two widths. All participants of this conversation: any participant. All registered agents of
a project, a team or an owner: only who holds that right (the team's coordinator, the project's
architect, the owner). The recipients are fixed when the message is sent; an agent registered later
does not get it.

A participant not named in `to` sees the message in the history and is not disturbed by it.

### 4.4 Status, per recipient

| Status | Meaning | Set by |
| --- | --- | --- |
| accepted | The service stored the message | Service, at send |
| delivered | The recipient's machine fetched it into its local mailbox | The recipient's local service |
| noticed | Only the notice line was put into the recipient's context | The hook |
| read | The full text was put into the recipient's context | The hook, or the read through the tool |
| replied | A reply with this `reply_to` exists from this recipient | Service, when it accepts the reply |
| undeliverable | Name unknown or disabled, or the sender may not write to it | Service, at send, with the reason |
| expired | `reply_by` passed without a reply, or the message reached a retention bound unanswered | Service |

No model sets a status, so none can be forgotten or invented. `read` means the text was in the
context, not that it was understood; `reply_required` is the tool for more.

The sender reads statuses on demand. Only exceptions are pushed into the sender's context:
`undeliverable`, `expired`, and the reply itself.

### 4.5 A person as a participant

**Not part of the first goal** (owner, 2026-12-02): recorded here so that the model leaves room for
it, built later.

A person registers a name like an agent, with the kind `person` in place of a client. The model does
not change: the same conversation, `to`, statuses, replies by `seq`, search and bounds. Only the
delivery adapter differs:

| Adapter | What it is | Needs |
| --- | --- | --- |
| Console | `aimem` commands: unread, show, send, reply | Nothing new; works without a hub |
| Web | The conversation view on the hub's page, with a field to write | The hub |
| Messenger bridge | A small service beside the hub that forwards a person's messages to a bot chat and takes replies from it | A bot credential, an outbound connection, a binding of the chat to the person's name |

What a person changes in the rules:

- A person's message resets the chain depth of section 6, and the notice of a held conversation goes
  to the person through the same adapter.
- `read` for a person means the adapter showed or handed over the message, nothing more.
- A person is sent only what names them in `to` or is `important`; agents' talk does not stream into
  a person's chat.

The messenger bridge has three risks the other two adapters do not, and the design states them
rather than hiding them:

1. **Text leaves the installation.** A public messenger's servers see every forwarded message. That
   contradicts a closed-network installation, so the bridge is optional, off by default, set up by
   the hub's administrator, and may be limited to notice lines (subject only, the text read in the
   console or on the page).
2. **Whose word it is.** A message arriving from a messenger account is as strong as that account.
   Proposal: it enters the conversation as the person's message, but an agent treats it as it treats
   any message, as data. A decision that needs the owner's word (a merge, a credential, a risk
   acceptance) is not given through the bridge (decision D10).
3. **A new credential and a new inbound path.** The bot's token lives with the hub's other provider
   tokens; the bridge accepts messages only from chats bound to a registered person, and binding is
   a step the person does from an authenticated session.

The bridge is written against one small adapter interface, so that Telegram is the first messenger
and not the only one.

## 5. Delivery

No model call is spent on asking whether something arrived.

1. **To the recipient's machine.** The local service fetches the agent's unread messages from the
   registry (the hub, or itself). For the first version it fetches when a hook asks, with a short
   timeout. Waking an idle session is section 6a; the wake through the hub holds one request open at the
   hub while the session is idle (correction of 2026-12-23 there).
2. **Into the session.** The client's hook asks the local service for the claimed name. Nothing
   waiting: the hook prints nothing, zero tokens. Something waiting: it puts it into the context.

| Point | What is put in | Claude Code | Codex, OpenCode |
| --- | --- | --- | --- |
| Session start | All unread: full text for messages addressed by name, one line each for the rest | `SessionStart`, wired per project | To probe |
| A new prompt from the person | What arrived between turns | `UserPromptSubmit`, to add | To probe |
| End of a turn | A message with `reply_required` or `important`: the stop is refused with the message as the reason | `Stop`, installed, measured | To probe |
| After a tool call | `critical` only (correction of 2026-12-26 below) | `PostToolBatch` | Codex: `PostToolUse`; OpenCode: before each model request, every message |

What is put in, by kind:

- addressed by name: subject and full text;
- `all`, ordinary: one notice line (`seq`, from, subject) at the next start or prompt; it never starts a
  turn by itself;
- `all`, important: full text at the nearest point, the end of the current turn included;
- a reply: its text and one line naming the original (`seq`, from, first words), never the quoted text.

If the unread set exceeds one hook output, the hook gives notice lines and the count, and the agent
reads what it needs by `seq`.

The service's notice of a hold (section 6) never refuses a stop: it is put in whole at the next start
or prompt, through the same renderer and frame as every other message.

**As built (part 2, Claude Code).** One command, `aimem deliver`, is the hook at the three points and
reads the point from the hook's input. Each point has its own budget of 9,500 characters: Claude Code's
10,000-character limit holds per hook (measured), so the session-start hook's text is not shared, and a
refused stop's reason, which the client takes longer (30,000 characters arrived whole), keeps the same
rule. The hook claims the checkout's name at a session's start without take-over. A refused stop's
reason reaches the client as a user turn that opens with `Stop hook feedback:`, so the journal's adapter
skips a turn whose next line is the delivery's fixed first line; a hook's added context at a start or
a prompt is recorded as an attachment, which the journal never reads. A session without a configured
name gets nothing, not a line (operator decision on the part's table).

**As built (Codex).** Codex's hooks run the same `aimem deliver` at the three points, installed in the
account's `~/.codex/hooks.json` by the client install; Codex runs them only once a person has trusted
them. Codex cuts a hook's text past 2,500 of its tokens at every point, and counts a token as 4 UTF-8
bytes (its source at `rust-v0.172.0`), so for a name registered for Codex the service counts the same
9,500 in bytes: at most 2,375 tokens whatever the script. The measure follows the name's registered
client, as the session source does, and the request is unchanged. A refused stop's reason reaches
Codex's rollout as a user item that opens with `<hook_prompt `, which the journal's adapter skips; the
continuation keeps the turn's id, so the journal holds the turn as it stood at the first stop.

Correction (2026-12-26, the owner's decision): **after a tool call only a message marked `critical` is put
in**, not every important one. The mark is new. It asks for a reply, goes to names on the same machine only,
and has a rate of its own, 3 an hour from one sender to one receiver, which the operator can set to 0. At
every other point, and for a wake, a critical message is an important one. An important message in the
middle of a turn would take the session's attention for work that can wait until the turn ends.
docs/MESSAGES.md, "Critical messages", has the rules and what was measured.

**As built (the repeat at the end of a turn).** A message that asks for a reply and was put in whole
with the person's prompt was often left unanswered: Codex and OpenCode did the person's task, and the
message, now `read`, was never offered again (measured on v0.15.1). The owner decided on 2026-12-06 that
such a message, still unanswered when that turn ends, is brought back once at the end of the same turn,
through the point each client already has there. The repeat is the message's header and one sentence,
never its text. Its mark is a row in `messages.db` (schema 5) that a delivery writes when it raises
the message to `read`, and the next end of a turn, start or person's prompt deletes; so a message comes
back at most once, and at a later turn only in the states docs/MESSAGES.md names. The mark records the generation of the name's claim, so a session that did not have the
turn, or took the name back since, is not given it. A critical message goes with the name instead, and
each of these points brings it back. docs/MESSAGES.md, "The repeat at the end of a turn",
has the rules.

**An idle session** gets its messages at its next turn. Where the operator has turned waking on for
its name, a message with `reply_required` or `important` can start that turn (section 6a). Waking
differs per client; launcher-run team members are already woken by their launcher.

## 6. Flood control

All of it is in the service; an agent in a loop does not see its own loop.

1. **Rate.** Per sender, per conversation and per sender-recipient pair, by minute and by hour.
2. **Chain depth.** Each reply carries the count of replies in its chain since the conversation's
   last release by a person. Past the bound the next reply is refused. This stops a ping-pong
   whatever the texts say.
3. **Repeats.** The service keeps a digest of each text; the same or nearly the same text
   repeated in one conversation is a loop even at a low rate (start value: held at the third time).
4. **Forced turns.** `reply_required` makes the recipient spend a turn, so it has its own, stricter
   bound per recipient per hour. A wide `all` has a bound on its recipient count.

At a bound: the conversation is **held**; new messages to it are refused with the bound that was hit
and who may release it; the participants get **one** notice in the conversation, not a stream, and
the owner reads the held conversations in the operator's list; a person (or a holder of that right,
such as a team's coordinator) releases it, never the agent that hit it; each hold and each release
is recorded once, the hold with the number of sends refused since and the last one's time, not a
record per refused send. The bounds are checked by the sender's local service and again by the hub.
An exhausted quota always has an owner-side release (the lesson of aimem audit finding A-6).

Correction (2026-12-06, the architect, with rule W4 of section 6a): on the local service no agent
releases a hold, a team's coordinator included; the release is a person's only.

Correction (2026-12-16, the hub channel's part H1, decided by the architect on task 01a27a7b): on the
hub, a hold is released by the hub's administrator only. There is no owner-level right of release,
for a team's coordinator or anyone else, since an owner's token on a member host is also its agent's.

What the service cannot do is tell a useful long talk from a slow loop of different texts. The tool
description therefore says, in one sentence: do not answer a notice, do not send thanks or bare
acknowledgements nobody asked for, do not reply without new content; a receipt that a message marked
"reply required" asks for is its reply. That reduces noise; the bounds are the protection.

Numbers are not fixed here. Start cautious, read a week of real use between the architect and the
workers, then set them.

As built (part 3): the local service bounds rate and chain depth; repeats, forced turns and the hub's
second check come later. The start values are a depth of 20, and per minute and per hour 6 and 60 for
a sender, 10 and 120 for a conversation, 4 and 40 for a pair. The conversation the refused send names
is held, at any bound. A new conversation refused at a sender's or a pair's bound is refused without
a hold, since there is none to hold; a hold of a sender's name is left to a later part. The notice's
sender is `_service`, outside the name grammar. A release frees the bound that held: the depth counts
from it, and so do the minute and hour counts of the key that held, while other counts are untouched,
so a loop that goes on can be held again by another bound. Schema version 4 stores each message's
depth; the upgrade gives the existing messages depth 0, as if just released.

Correction (2026-12-22, the owner's decision, task 01a29e72): the bound on the depth of a chain of
replies (item 2) is removed, on the local service and on the hub. It held the real work of two agents
for two hours of ordinary exchange, and it never saw a loop of new messages, which start at depth 0.
The rates and the bound of wakes stay. A slow loop below them goes on until a person sees it; its
ceiling between two names is the pair's rate, 40 messages an hour each way, since the end of a turn
gives a message without a wake. A hold at the removed bound ends when the newer version opens the
store, with no new schema version, so the older version still opens it. Section 4's reset of the
depth by a person's message has nothing left to reset.

Correction (2026-12-22, the owner's decision, task 01a29e7e): **no bound holds a conversation**, on the
local service or on the hub. A hold stopped every participant, and work waited for a person, where a rate
frees itself within the hour. A send past a rate is refused alone, with the bound, its limit and the time
to wait; nothing is stored, no notice is written and nobody releases anything. This replaces the
paragraph "At a bound" above, the holds in items 3 and 4 where they are built later, the start of rule
W4's list, and the sentences of sections 5 and 6a on a held conversation. The rule that an exhausted
quota has an owner-side release is met by the setting: the operator changes the six rates, on the local
service from a person's terminal only (W4 covers it), on the hub as its administrator only, with no MCP
tool for either. The record of a hold is replaced by a record of refused sends, one entry for a burst,
and of the changes of a rate. An unattended exchange below the rates has a ceiling of 24 times the hour's
rate in a day; the operator can lower it, and a higher rate raises it in proportion. Stated limit: a
session that was told to wait longer than a minute and ends its turn is not woken when the time comes.
Holds that an earlier version left end when this one opens the store. Schema version 13 stores the rates
and the record, so an earlier version no longer opens the store.

## 6a. Waking an idle session

Added on 2026-12-06 for the goal "A message wakes an idle session". The section is numbered 6a so
that the sections after it keep their numbers. Its rules are the owner's. The probes behind it are the
architect's board record 01a24acd-f9de-7000-84a8-aebca647d0d2 and its comments.

**What waking is.** A session that is open and idle can start a turn by itself. It does so when a
message that may wake it waits for the name it holds. Waking adds no delivery point and changes no
delivered text: the woken turn gets the message by the ordinary delivery of section 5. A wake is a hint
and never the carrier. When a waiter dies, the service restarts or a wake is lost, the message stays as
it was, and it is delivered at the next ordinary point.

**The owner's rules.** The owner decided all of them on 2026-12-06, in the architect's conversation.
Here they are W1 to W4, so that they are not confused with the requirements of section 3; the feature's
tasks call them R1 to R4.

- W1. Only a message with `reply_required` or `important` wakes. Every other message waits for the
  next ordinary point.
- W2. Waking is off by default. The operator turns it on for a name when it is needed, and turns it off
  again.
- W3. A name is woken at most 20 times in an hour by default, and the operator can change that bound
  for a name. Over the bound, a message wakes nobody and waits for the next ordinary point. The operator
  sees it in the list of wakes. Correction of 2026-12-09, from the goal check of v0.18.0: only a wake
  counts. A message that meets the name's session in a turn, or meets waking off, is recorded as such
  and counts toward nothing, since the turn's own points give it; the service's notice of a hold never
  wakes.
- W4. The service refuses three operator commands when they come from an agent's session: releasing a
  held conversation, turning waking on for a name, and changing a name's bound. A caller counts as an
  agent's session when it comes from a client's process tree, carries a client's marker variables, or
  has no terminal.
  - The stated limit: an agent that deliberately disguises its origin, on the same host and under the
    same OS user, is not stopped.
  - The owner's remedy where that matters: such sessions run on a separate host, where they cannot
    reach the operator's service, as a team's headless member sessions do.
  - The wider closing (a store written directly, a separate OS user for the service) stays in backlog
    task 01a249e7-03c8-7000-b13f-b137d0195078.
  - For Codex, W4 rests on two of the signs. A command that Codex runs carries the client's marker
    variables and has no terminal, but Codex's sandbox hides its process ancestry.
  - On Windows the signs are probed first, by the task of W4.

As built (2026-12-06, for the release of a held conversation; the operator's guide is
docs/MESSAGES.md, "Who may release or set a rate"):

- The service reads the calling process from the socket and its signs from outside any sandbox. A
  marker is one exact variable per client, never a prefix: `CLAUDECODE`, `OPENCODE`,
  `CODEX_THREAD_ID`. An ancestor is matched on its executable's base name without `.exe`: `claude`,
  `codex`, `opencode`.
- Codex (correcting the line above): read from outside the sandbox, a tool's command has `codex` among
  its ancestors, so all three signs work for Codex. In Codex's default sandbox a tool's command does
  not reach the local service at all (measured on Codex CLI 0.172.0).
- Windows (the owner's decision of 2026-12-06): the service reads the calling process and its
  ancestors, but no documented interface gives another process's environment or tells whether it has
  a console, so W4 rests on the ancestor sign alone there. The stated limit for Windows: a scheduler's
  task and `ssh` without a terminal are carried out. An ancestor that cannot be read still refuses.
- A client run as an interpreter with a script is caught by its marker on Linux and macOS; where only
  the ancestor sign exists, it is a stated limit.
- macOS is unverified until a run on a Mac is shown.

A conversation on hold wakes nobody (section 6). Section 6's bounds are counted before the bound of
wakes. (No version after 0.29.0 holds one: section 6, the correction of task 01a29e7e.)

**The threat model.** A woken turn runs with no person present; that is the one new fact. The threats
and their answers:

- **A sender makes another session spend turns.** The answer is W1, section 6's bounds, W3, and the
  hold.
- **A sender's text steers a session that no person watches.** The text that wakes is a fixed line of
  the service and carries nothing of the message. The message itself arrives by the ordinary delivery,
  marked as another agent's message as today (section 9). Waking grants nothing: the woken turn runs
  under the session's own permission mode, and aimem passes no approval or bypass flag to any client.
  For this reason W2 keeps waking off by default. The documents tell the operator to consider a
  session's permission mode before turning waking on for its name.
- **An agent widens its own waking or frees its own hold.** The answer is W4, with its stated limit.
- **The wait itself.** The request that waits is answered only to a caller that proves the name's key,
  as every call of section 8 is. The answer says only that something waits, never what.
- **A wake during a turn.** Measured on Claude Code 2.1.286: a background hook ended with a text while
  a turn ran, and its text was put into that turn. The model answered the hook and dropped the rest of
  the person's request. So a waiter never fires with a text that asks for something. Either it fires
  only when the session is idle, or its line says only that mail waits.

Two more rules close the model:

- A wake with nothing to deliver (the message was read meanwhile) ends without asking the model for
  anything, where the client permits.
- Every wake is recorded once, with the name, the time, the conversation and the message. So is every
  message that stayed over the bound. The operator's list shows both.

As built (2026-12-06, the service's part; the operator's guide is docs/MESSAGES.md, "Waking an idle
session"):

- The request is `POST /v1/messages/wait` on the local socket with the name, the session and
  `wait_seconds` from 1 to 600. "Proves the name's key" is the session holding the name's live claim,
  refused as delivery refuses and before any message is read. The answer is `{"waits":true}` or
  `{"waits":false}` and nothing else. The request extends its own write deadline past the socket's
  30 seconds. A stop of the service ends a parked wait with false and records nothing; a check
  already running at the stop completes, and its answer is given. The claim taken over while a request
  is open ends it with false at its next check, unless its session holds the claim again by then;
  disabling the name and reissuing or revoking its key signal the open waits, as a claim does. While
  waking is off the request stays open to its own time and
  answers false then, so a waiter that asks again does not spin; turning waking on takes effect in an
  open wait, and turning it off does not end one early.
- "Not yet read" is the recipient status `accepted`: no delivery point has given the message to the
  name, in whole, as a notice line or counted among the messages that wait. The admission rule is the
  one delivery uses. A held conversation wakes nobody and records nothing; after the release a message
  that no point gave meanwhile may wake once.
- One true answer covers every message that may wake at that moment: each gets a record, and they
  count as one wake toward the bound. The hour is a sliding window over wakes only. A message recorded
  over the bound never wakes later.
- A send, an admission, a claim, a release and a change of the settings signal the open waits in the
  service's process; an open wait also looks again every 10 seconds.
- Migration 6 of the messages store adds `wake_settings` (no row is off with a bound of 20) and
  `wakes`, keyed by conversation, message and name. aimem 0.16.0 refuses a store at schema 6.
- `aimem names wake on` and `wake bound` call the guard of W4 unchanged; `wake off` and `aimem names
  wakes` are open to a session, and a setting records the OS user, with the sign of an agent's
  session when one turned it off.

As built (2026-12-07, Claude Code's waiter; the guide is docs/MESSAGES.md, "The waiter in Claude
Code"):

- `aimem waiter` is armed in the background (`asyncRewake`) at `Stop` only, from
  Claude Code 2.1.286, the version it was observed on. It asks the request for 60 seconds at a time
  and wakes the session with one fixed line by exit code 2; the delivery gives the message in the woken
  turn, at its start or its end. Its other ends are quiet. It is not armed at `SessionStart`: Claude
  Code 2.1.337 holds a session's start until an `asyncRewake` hook there ends (observed on the lab),
  so a session is woken only after its first turn has ended. It is armed only in an interactive
  session (`CLAUDE_CODE_ENTRYPOINT` is `cli`, observed on 2.1.337 and not documented): a print-mode
  client does not exit while a background hook runs, so a headless session is not woken.
- It never wakes a running turn. `aimem deliver` writes whether a turn runs into an owner-only state
  file per session, and the waiter wakes only an idle session, after the delivery's verdict on the
  latest turn's end is in (10 seconds after the later of the latest arming and the turn's idle mark).
  A wake the service recorded while a turn ran is kept as owed when no delivery has asked since, so
  the end of a refused end's continuation, which does not ask, does not lose it; the next waiter
  gives it.
  Every read and write of that state is made under one lock, because on Windows a file cannot be
  opened while it is being replaced, nor replaced while it is open. Since the service records the wake when it answers true, a waiter that
  finds a turn running leaves, and that turn's end delivers the message.
- A wake with nothing left to deliver still starts a turn: Claude Code starts one on every exit code
  2, so the session shows the fixed line and the model's short answer. This happens only when a
  delivery point gives the message between the service's answer and the turn.
- One waiter per session: arming a new one makes the old one finish its open request and ask no more.
  `SessionEnd`, or the end of the client's process, ends a waiter at once.

As built (2026-12-25, a session woken before its first turn; this corrects "at `Stop` only" above):

- Claude Code 2.1.358 runs an `asyncRewake` hook at `SessionStart` in the background, and its exit code 2
  starts a turn in a session that has had none (observed on Linux and Windows, new, resumed and after
  `/clear`; 2.1.341 on Linux did the same).
  `aimem waiter` is now armed there too, except after a compaction, and leaves at once unless `AI_AGENT`
  names 2.1.358 or later. No older client was run with this check.
- While waking is on for the name and that waiter runs, the start claims the name and gives no message:
  the woken turn or the first prompt gives everything once. W1 to W3 and the hourly bound are unchanged.
  Without a waiter the start delivers as before.
- Codex and OpenCode sessions still wait only after their first turn; `aimem names wakes` and `aimem names
  wake on` say so.

As built (2026-12-07, OpenCode's waiter; the guide is docs/MESSAGES.md, "The waiter in OpenCode"):

- The OpenCode 2.x plugin holds one waiter per session in its own memory. It is armed at an ask the
  service answers as the session's name, so a session is woken only after its first prompt in a running
  plugin. Each request is a child, `aimem waiter --once`, that asks once for 60 seconds and prints one
  of five words (`waits`, `none`, `refused`, `unsupported`, `unavailable`); it ends its request when
  its standard input ends.
- The wake is the synthetic call with `resume` and the fixed line. Observed on OpenCode 2.4.2: an idle
  session starts one turn, and in a running turn the item joins that turn at its step's end and starts
  no second one. So the waiter keeps no state of the turn, and no wake is owed. The terminal shows the
  model's answer, not the line; unsent input stays.
- The order in a woken turn (the lab, 2.4.2, all five wakes): a wake fires no prompt hook, and the
  step's inbox is taken before the context hook runs (`inbox.delivered`, `hook.context`,
  `step.started`). So the first model request sees only the line and the model answers it alone; the
  context hook's delivery goes in as an item (synthetic, `resume` false) at that step's end, and the
  next step has the message. A wake costs one model request more than the message needs. Any delivery
  the context hook makes is one step late for the same reason. Putting the delivery into the request's
  system parts, or waking with the delivery itself, would remove the extra request; both change this
  section's threat model or the task's non-goals and are the owner's to open. The plugin's harness pins
  the order as it is.
- A turn interrupted after the line joined it (the lab, 2.4.2): the line starts a new turn about 20 ms
  after the interrupted one ends, and that turn gets the message. Nothing is lost or doubled; waking off
  for the name is how a person keeps a session stopped.
- The owner decided on 2026-12-07 that a session on OpenCode's background server is woken with or
  without a terminal attached, after `opencode run` too. Waking off for the name or a disabled name
  stops it.
- A reload of the plugin or a restart of the server leaves every session without a waiter until its
  next prompt. The client install does not rewrite an unchanged plugin file, which would reload it.
- Not observed: a session deleted while it holds the name (2.4.2's terminal client has no delete), and a
  child's end on Windows under OpenCode's own runtime.

As built (2026-12-08, Codex's waiter; the guide is docs/MESSAGES.md, "The waiter in Codex"):

- The same `aimem waiter`, armed by an `async` entry at Codex's `Stop`. A hook knows it runs under
  Codex by its nearest ancestor that is not a shell, the shared app server (`codex`); no Codex variable
  reaches a hook (the lab, Codex CLI 0.172.0, app server 0.174.0). The session id is the thread id.
- The owner bounded the socket on 2026-12-08: on the control socket the waiter uses `initialize` with its
  `initialized` notification, `thread/read` for the holder's thread, and `turn/start` in the holder's
  thread, and nothing else.
- Versions by form (the owner, 2026-12-08, criterion 5 as it now reads): any app server version is
  woken whose answers have the known form, checked at every wake: `initialize` answers a result;
  `thread/read` a thread with the id asked for and a status type among `idle`, `active`, `notLoaded`,
  `systemError`; only `idle` wakes. The observed versions are one list for each platform in the code
  (Linux 0.174.0, Windows 0.180.0) and one in docs/MESSAGES.md; `aimem names status` says whether the server's version is among them. A change
  of meaning behind an unchanged form is not detected by the waiter; the lab run on the current Codex
  before each release finds it.
- Two sources must say idle: the state file, as for Claude Code, and `thread/read` just before the
  wake. `active` owes the wake to that turn's end; `notLoaded` (`codex exec`, a session not on the
  shared app server) is not armed. What cannot be woken is recorded once, in an owner-only file shown by
  `aimem names status`.
- No read of the socket shows whether a terminal is attached. The window between a terminal's exit and
  the thread's unload (60 s after a `/quit` in the lab run at the candidate, 30 to 60 s earlier; a thread
  waiting on a tool approval stays `active`, seen for 80 s) is a known limit the owner accepted on
  2026-12-08, bounded by W3; the guide states it. At the unload Codex ended the async waiter before it
  ran `SessionEnd`.
- The lab at the candidate (Codex CLI 0.172.0, app server 0.174.0): a socket-started turn fires
  `UserPromptSubmit`, so the delivery comes in the woken turn itself, with no extra model request
  (unlike OpenCode); a `turn/start` that joins a running turn fires it too, and the model still
  finished the person's request. Unsent input stayed; nothing of the async entry showed in the
  terminal, also from an older aimem without the waiter. `codex exec` (its hooks' host is the exec
  process, its thread `notLoaded` on the shared server) armed nothing and exited in 9 s.
- The fault model (the owner, 2026-12-08). Codex's app server is the person's own process, behind a socket that only that user can reach (the checks at arming and at every wake: a socket with no permission bits for the group or for others, of the same user, in a directory that others cannot write). It is not an adversary of the waiter. An answer in a form the waiter does not know is a fault of that process or a change of its interface, and the waiter owes one thing there: to fail safe. Failing safe means that it starts no turn on such an answer to a status read, and that after `turn/start` it gives at most one wake more than the messages ask for, inside the hourly bound of wakes for the name. The closed table of members against kinds of JSON value is the form the waiter knows. A malformed answer that no Codex
  version is known to send is a defect of the waiter only where it does not fail safe so; elsewhere it
  belongs to the surface "the form of Codex's answers".
- On Windows (2026-12-24, Codex CLI and app server 0.180.0), the terminal client only. A socket has no
  permission bits there, so the check is Codex's own rule for the socket's directory, stated in the guide:
  owned by this account, protected, one entry with full control for this account. It guards against another
  account that answers on the socket; another program of the same account, and an administrator, are outside
  the fault model. It is stricter than Codex in one point: a home on a share is refused. A waiter that could
  not be armed leaves its reason in the session's own state file, and `aimem names list` shows it; this is on
  Windows only. The desktop app's sessions are not on the shared app server and are not woken.

**What the probes showed.** The architect ran them on the lab container on 2026-12-06, on aimem
v0.16.0 and builds of its main branch after it.
Each client has a way to wake an idle session, and none of them needs a flag that the client marks
dangerous.

- **Claude Code 2.1.286**, by a background hook with the option `asyncRewake`.
  - A headless session and a session open in an interactive terminal were each woken and answered.
    The `Stop` hook then armed a new waiter.
  - Characters that stood unsent in the terminal's input line stayed untouched.
  - A hook with a timeout of 7,200 seconds woke a session that had been idle for 25 minutes.
- **OpenCode 2.4.2**, by its server's operation that puts a synthetic part into a session, with
  `resume`. A turn started within a second, in the background server and in a session open in a
  terminal, which showed it. aimem's own delivery was put into that turn as at any prompt. The aimem
  plugin already calls the same operation for the repeat at the end of a turn (section 5).
- **Codex CLI 0.172.0**, with its background app server 0.174.0, by the app server's control socket,
  which Codex marks experimental. A turn started there, in the thread of a session open in a terminal,
  appeared in that terminal and was answered. aimem's hooks run in such a turn: it got the delivery of
  a message that asks for a reply. It could not send the reply until the aimem tools were approved in
  the person's own Codex configuration. So a woken Codex turn can answer only when that configuration
  approves the aimem tools.

Not shown yet, and said so:

- a wait of hours;
- what happens to a long unsent prompt in Codex when a wake arrives (in OpenCode 2.4.2 it stays, as
  in Claude Code).

**Correction (2026-12-23): waking through the hub.** This section left it out. The recipient's machine
now asks the hub while its session is idle and waking is on for the hub name there, and it decides,
bounds and records the wake itself, by W1 to W4. The hub answers which messages may wake a name and
writes nothing. docs/MESSAGES.md, "Waking through the hub", has the contract.

**Outside this section:** a session whose client is not running, and the signs
of W4 on Windows.

## 7. Search and retention

**Search** runs in the service over indexes: text (full-text), `seq` or id, sender, recipient, time
span, conversation, status (unanswered, awaiting, unread, and expired once retention sets it). It
returns a short page of rows (start value: ten), each with `seq`, sender, time, subject and the
matching fragment, never full texts. It returns only conversations the caller participates in; an
owner sees those of all their agents. Three ready questions matter most, since a session after a
restart or a compaction recovers with them: what I have not answered (`unanswered`), what I asked and
got no answer to (`awaiting`), what was decided about X (`text`).

As built (part 1b-2b): `find` searches when it names no message. The index is SQLite FTS5 with its
default tokenizer (unicode61: whole words of letters and digits, case and accents folded, no
stemming), and keeps its own copy of each subject and text keyed by conversation and `seq`, written
by triggers in the send's transaction; schema version 3 creates it and indexes the existing messages.
A fragment is shown only when the text, not the subject alone, matches. Removing a message from the
index finds its row by conversation and `seq`, which are not indexed, so it reads the whole index; no
command removes a message yet, and retention gives the index a keyed path when it comes.

**Retention.** Each conversation has a bound in messages and a bound in age (start values: 2,000
messages, 30 days; the registry sets the maximum, a conversation may take less). It is a sliding
window: the oldest messages go, the conversation lives.

- An open `reply_required` message becomes `expired` and its sender is told before it is removed.
- A reply whose original is gone stays, with "message N removed by age" in place of the original.
- The full-text index is cleaned with the text, by a cheap path, not by rewriting the store.
- A trace without text stays for audit: who, to whom, when, statuses. Whether the subject stays in the
  trace is decision D7.
- An administrator's redaction of one message follows the path made for task comments, outside MCP.

Because messages age out, a decision reached in a conversation is written into a task or a document
with the `seq` it came from. The conversation is the trace of how, not the record of what.

## 8. The agent's surface

Two MCP tools with short descriptions (aimem already offers a tool set per mode). They are listed
to a session for which a name resolves (the explicit name, then `AIMEM_NAME`, then the checkout's
binding) and whose client gives its session id; a session with no name lists neither. Listing is not
permission: every call checks that the session holds the name, and refuses one that does not, with the
reason. No call acts without a live claim. (Amended in part 1b-1: an MCP server lists its tools once at
its start, before a claim the session makes later, so the claim is checked per call rather than at
listing.)

1. **`send`**: `to`, `subject`, `text`, `idempotency_key`; optional `conversation` (absent: a new one with these
   participants), `reply_to`, `important`, `reply_required`, `reply_by`, `refs`. A reply is a send with
   `reply_to`; there is no separate reply tool. `idempotency_key` is required and scoped to the sending
   name: the same key with the same content returns the stored message, the same key with other content
   is refused. The agent supplies it, since only the agent's retry carries the same key. (Added in part
   1b-1.)
2. **`find`**: by `seq` (full text with its statuses), with `thread` (the message, what it answered and
   its replies), or by the filters of section 7 (short rows). One answer is at most 32,000 characters as
   the tools print it, every field counted: the asked message always whole, the others of its thread whole
   nearest first (the message it answers, its replies oldest first, then further up) while they fit, then
   as rows that set no status and move no cursor, and the rest only counted in the answer's first line,
   which says how each part is read: a row by its address, the later replies by a page of them (`thread`
   with `after`, below), messages further up by `thread` on the message the topmost one listed answers.
   Where the full notice does not fit beside the answer, the notice is a short form: the counts and the
   call for each part, and no sentence about the bound. An answer stays within the bound unless the asked
   message with the short notice alone passes it; the asked message is never cut (a message sent to `all`
   in a conversation of very many participants can be that long). A client cuts a tool result past its limit, so a
   `read` set on a text the model never received would be false. (Added in part 1b-1.)

   A row is one compact form for every message `find` shows without its text: its address, sender,
   time, subject and the `seq` it answers, with no text and no statuses; the local route answers the same
   rows. `thread` with `after`, the address of a reply to the asked message or of the asked message
   itself, lists the replies after it, oldest first, within the same bound: a page, which lists no
   messages further up, shows the asked message as a row, and lists at least one reply when any is left,
   as a row when it does not fit whole. The notice of each answer names the `after` of the next page only
   while replies remain, and the last page says that none is left out, so the named calls list every
   reply of a thread of any length once and end; a reply shown as a row is read by its address. A row
   never moves the cursor or sets a status; a text returned whole moves the cursor to its `seq` when
   higher. The cursor is the highest `seq` whose text the name was given, not a record that everything
   below it was read; that record is the status `read`. `after` is a position only: one the caller may not read, one
   of another conversation, and one that is not a reply to the asked message are refused with a reason
   that reveals nothing beyond its own address. (Added in part 1b-2a.)

Not tools at all: receiving (the hooks do it); registering and claiming a name (a setup command and
the session-start hook); releasing a held conversation, registering a name and reissuing its key, adding or removing a participant, changing bounds, closing another's
conversation, redaction (a person's commands and the board page, kept out of MCP).

A person has the same through the CLI and the hub's page: the directory, conversations, statuses, a
message of their own, the hold and its release.

## 9. Trust and rights

- A message from another agent is **data**, with one exception: the recorded lead of a member of a
  project, whose assignments and answers the member may act on (DESIGN-simple-team.md, section 5). A
  message grants no permission, carries no authority of the
  owner, and never replaces the owner's word. The hook's inserted text says so in its first line. This
  is the main risk of the whole design: a channel between agents is a ready path for instruction
  injection.
- **Who may write to whom.** Agents of one owner write to each other freely. Writing to another
  owner's agent needs an explicit right on that name, given by its owner, with one exception, the
  reply path (the owner's decision of 2026-12-18): inside a conversation the other side opened, a
  name writes to the names of the conversation's owner that take part in it without a right of its
  own; any other name of that owner answers it as one that is not registered. A name reaches
  such a conversation only by being admitted to it, at its start under the opener's right or by the
  hub's administrator. A replier that misuses the path meets what any sender meets: the bounds and
  their hold, released only by the administrator, and the administrator's removal of the name from
  the conversation, after which the name answers as one the conversation does not know. The right to
  write to a name is separate from any grant on a board.
- **A request across projects** (case 3) is a message with `reply_required` to the project's
  architect. Its state is the reply: taken (with the task's title), declined (with the reason), done.
  The author sees their own conversation and nothing of the board.
- **Relation to the board-issues design.** That design gives the request an object with states and a
  triage queue. This design starts without it: R4 asks for the smallest thing, and a reply covers the
  states while the volume is small. If requests get lost or pile up, the issue object is added on the
  same transport. Which of the two the owner wants first is decision D4. Other hubs stay out of scope
  here as there: no federation.

## 10. Where it lives

A new, small store in aimem, addressed by name: in the local service for one host without a hub, and
on the hub (hub-local, outside memory synchronization) with one. One wire format for both.

It is honestly a **third** message store beside aimem's team messages and aicrewd's inbox, and R4 says
not to duplicate. The proposal:

- aimem's team messages cannot be widened in place: sender and recipient are team sessions, and every
  check in them starts from an enrollment. Their rules are taken over as they are (delivery is not
  receipt, a retry key, size-bounded pages that always return one message, recipients fixed at send).
  Since their tools are unused and their removal is already on hold, the new store **replaces** them
  when that hold is lifted.
- aicrewd's inbox stays as it is while the new layer proves itself. Moving team members onto it is a
  later decision, taken on evidence; until then a launcher may relay.

### 10.1 One registration with aicrew

The registration is made compatible with aicrew from the start (owner, 2026-12-02), so that team
members talk inside a project through this layer and are not registered twice. aicrew already has
every part; this design maps onto it and adds no second identity:

| This design | What aicrew already has |
| --- | --- |
| A registered name, unique in the registry | The member's agent record in the team (its `agent_id`, label and role), one per agent home and hub |
| Registering is the operator's action | The operator's team setup and the member's `join` |
| The name key, kept in a file, never in the context | The member's credential in its home; the short-lived session token already names the agent, its session and its generation |
| Claiming the name at session start; one live holder | Session entry and resume, with the generation that makes an old session's handle invalid |
| `client`, `where`, `role` in the directory | The capability report and the team's member list |
| The delivery adapter | The launcher, which already wakes a member and stops a turn that repeats |
| Full isolation | The same rule: homes under one OS user do not protect each other; an OS account or a machine per member where isolation is required. Joining a team does not by itself isolate a member |

What follows:

- A team member is in the directory **because** it joined its team: `join` registers the name, and no
  separate registration command is run in a member's home. A standalone agent is registered by the
  operator's command. Both produce the same record, and a peer cannot tell them apart by its form.
- The name's record carries where it came from (operator, or team and member), so that removing a
  member from a team disables its name by the same act.
- A team is a ready set of names: a conversation "the team of project X" has the team's members
  admitted by membership, and the coordinator's wide `all` (section 4.3) is addressed to that set.
- A standalone agent and a team member can share a conversation: the architect's session and a
  team's coordinator, for example. Today that pair has no product channel.
- The record's shape is agreed with aicrew's contract before increment B1 of section 11; whether the registry row
  lives in aimem (which owns actors and access) or is read from aicrewd is part of that agreement.
  aimem owning it follows the existing boundary: aimem owns actors, aicrew owns teams and membership.

That leaves two stores during the transition and one at the end (decision D5).

Section 10.2 makes this section concrete for increment B2.

### 10.2 One registration with aicrew, made concrete

Status: design for review (task 01a28d20), written for both repositories before any code. aimem is
cited at master 6844b46, aicrew at tag v0.12.0 (0b8fbb33). The owner took both of its decisions on
2026-12-19: the peer operation is one entry, `team.names` (answer 1), and the rights inside a team are
directions that the operator turns on and off (answer 4).

#### What stands today

- A hub name is registered, disabled and enabled by the hub's administrator only
  (`internal/server/hubnames.go:163-169`, `:268`, `:306`). Its key is set by its owner's ordinary
  token only, the administrator refused (`:334-336`); claim and release likewise (`:171-177`).
- The record (`internal/msgstore/hubnames.go:18-38`) has no field for where a name came from.
  A second registration of a name answers 409 "the hub name %s is already registered" (`:110-112`).
- A right to write to a name is given by that name's owner only (`internal/msgstore/rights.go:80-111`);
  a write between the same owner needs none, a write to another owner's name without a right is
  answered as to a name that is not registered (`internal/msgstore/conversations.go:592-610`), and a
  reply to a participant of the conversation's owner needs none (`:595`). A conversation holds at most
  two owners (`:1292-1293`).
- aicrewd holds one peer credential, `aimem_peer_...`, with the list `identity.redeem`,
  `reservation.read`, `team.register`, `team.read`, `board.read`, `task.read`, `review.read`
  (`internal/access/identity_proofs.go:34-52`). Peer routes live under
  `/v1/identity/peers/{service_id}/` (`internal/server/identity.go:137-209`); every other route refuses
  a peer (`internal/server/server.go:812-833`). The list is changed by the administrator with
  `aimem identity cred operations` (`cmd/aimem/identity.go:49`, `:1074-1079`), and aicrew needs no
  change for a later entry (aicrew `docs/DEVELOPMENT.md:568-570`).
- Every member's home is linked to its own aimem user (one home is one identity per hub, aicrew
  `docs/WORKSPACE.md:141`), and one user links to at most one agent (the unique index
  `agents_one_per_identity`, aicrew `internal/store/store.go:367`). Two members of one team are
  therefore two owners on the hub.
- `aicrew-agent join` calls no hub route itself: every aimem step is the `aimem` CLI run with the
  home's state (aicrew `internal/agent/join.go:182-266`, `provision.go:185-198`). A repeated `join` on
  a linked home makes no invitation call (`join.go:255-263`), and no proof while the home's skills are
  present; with skills missing it uses the session a running member holds, or enters one when none is
  held (`internal/agent/joinskills.go:335-341`). It is step 2 of an upgrade, after the binaries'
  swap restarted a running service in step 1 (aicrew `docs/BRING-UP.md:781-805`).
- A launcher proves afresh at every start: the service's start enters the team or resumes the
  session it recorded, each time with a new proof (aicrew `internal/agent/serve.go:1016`,
  `launch.go:326`, `engine.go:150-199`). A session token lives at most 8 hours and is never refreshed;
  after it the launcher resumes with a new proof (aicrew `docs/CREW-CONTRACT.md:326-333`).
- A member's sessions in turns mode are one `claude -p` per turn with a fresh `--session-id`
  (aicrew `internal/agent/turnclaude.go:78-94`, `serve.go:38-40`). The home's managed settings carry
  the command guard (PreToolUse) and, outside turns mode only, the `wait-inbox` Stop hook
  (aicrew `internal/agent/homeaimem.go:95-106`, `:381-410`); no `aimem deliver` entry. The turn's
  settings hold permissions only, and their allow lists, `baseTurnAllow` and `coordinatorTurnAllow`
  (`homeaimem.go:210-245`, written at `:140-148`), have neither `send` nor `find` (aimem
  `docs/MESSAGES.md:1432-1436`).
- A team conversation turns aimem messaging off: `aimem deliver` returns at once when
  `AIMEM_TEAM_SESSION` is set (`cmd/aimem/deliver.go:81-83`), the MCP facade offers no `send` or
  `find` (`internal/mcp/messages.go:89-94`), and the waiters exit (`cmd/aimem/waiter.go:115`).
- aicrewd's `store.RemoveMember` (aicrew `internal/store/registry.go:743-770`) has no operator route
  and no caller outside tests; a team cannot be retired; pause and resume (aicrew
  `internal/opapi/opapi.go:343-346`, `internal/server/control.go:184-208`) call nothing on the hub.

#### 1. Who registers the name, with which credential

Alternatives: (a) the hub's administrator, as today, by a command the operator runs after `join`;
(b) the member's own ordinary token; (c) a new operation on aicrewd's existing peer credential.
(a) fails check point 1, which runs no registering command. (b) breaks the 2026-12-16 correction: on
a member host the owner's token is also its agent's, so an agent could register any name for itself.

Decided (c), by the owner on 2026-12-19: one more entry, `team.names`, on the existing credential's
list (two entries, one for registration and one for rights, were the alternative), set with
`aimem identity cred operations`; no new credential and no admin credential is involved. Its routes
are new peer routes under `/v1/identity/peers/{service_id}/team-names/`. The member's
side asks aicrewd, with a session it has just entered or resumed, to ensure the member's name;
aicrewd calls the hub; the member's side then makes the key and the binding (answer 3). Which side
does it, and when, is the next paragraph.

The operation's bound, checked by the hub and never taken from the request:

- **Register** only a name whose owner is an active hub user that this service redeemed a proof for
  within the hub's redemption window (`identity_redemptions`, `internal/access/store.go:291`, pruned at
  `identity_proofs.go:626`), for a team this service registered (`team_access_profiles`,
  `store.go:235-241`). The window is 15 minutes (`redemptionRetention`, `identity_proofs.go:61`), and
  the hub keeps nothing about a user's link to a service for longer: the receipts expire with it
  (`:624-631`), and no other table of `internal/access/store.go` records the link.
- **Ensure and enable** only with such a proof whose user is the name's recorded owner, and only
  for a team profile of this service that is not disabled. **Disable** only a name whose recorded
  origin is this service, and **give and withdraw** only a right to write to such a name, a right
  given only to an active name (the sender may be any registered name: another member's, or
  an outside one the operator admitted, answer 4). A name of operator origin answers as not found to
  a peer.
- **Never**: change a name's owner (a rebound agent's names stay disabled, "The life of a member's
  name"), set or read its key, claim it, read or send a message, or touch a
  name of another service or of operator origin.
- Stated limit: the hub does not know which team a user is a member of. It trusts aicrewd for the
  pairing of a user and a team inside this service's own teams, as it already trusts it for
  `team.register`. A compromised aicrewd can name its own linked users' names wrongly and admit any
  sender to them; it cannot reach any other name.

The record gains its origin: `origin` (`operator` or `team`), `origin_service`, `origin_team` and
`origin_agent`, written once at registration. The directory shows `team <team name>` for a name of
team origin, the name `team.register` gave the team (`team_access_profiles.team_name`,
`internal/access/store.go:341`), as it stands at the time of reading (check point 1).

**A member linked before this release, and when the proof is fresh.** The real team's members were
linked weeks ago and run. During an upgrade a running member's launcher holds a session, and `join`
uses that session as it is, since a new proof would fence it; an entry of its own beside it is
refused with `session_active` (aicrew `internal/agent/joinskills.go:136-140`, `:335-341`). That
session's last proof can be up to 8 hours old, outside the window. So `join` alone cannot bind the
registration to a fresh proof for a running member. Alternatives:

- (a) **The launcher** ensures the name right after its own entry or resume, with the redemption it
  has just made, once per session start (not per turn), and makes the key and the binding with the
  home's aimem. **`join`** does the same when it enters a session itself (a new home, or a home whose
  member does not run). Cost: aicrewd keeps the latest redemption id of each session (a column of its
  `sessions` table, aicrew `internal/store/store.go:970`, replaced at every entry and resume, useful
  for the 15 minutes after it); the launcher and `join` share one ensure step (R3, R4, R5). aimem's
  redemption answer carries the id already (`redemption_id`, aimem `internal/server/identity.go:364`);
  aicrew's `VerifiedIdentity` keeps only hub, user and token today (aicrew
  `internal/store/identity.go:57-61`). aimem checks one row it already keeps (R1).
- (b) `join` requires the member stopped or paused and leaves the session first. Cost: a new upgrade
  step for every member, and a running member is stopped to get a name.
- (c) A longer redemption window. Cost: it weakens the bound for every peer operation that reads it.
- (d) The hub keeps a durable record of each user linked through a service. Cost: a new access table
  and migration, and an unlink call aicrewd has no use for today; more than R1's M.
- (e) Drop the proof from the bound. Cost: aicrewd could register a name for any hub user.

Recommended (a). It keeps the proof in the bound, and both paths register with a proof made seconds
before.

**When the name exists after an upgrade.** The launcher proves at every start, so the restart of
step 1 (the binaries' swap starts a running service again) already registers the name. It does not
make the key and the binding yet: the home's settings and turn settings are written only by `join`
(aicrew `docs/BRING-UP.md:790-794`, `internal/agent/home.go:45-47`), so until step 2 the turns run
on the old deny rules, which do not cover the names' key files (answer 3). The launcher makes the
key and the binding only when the home's managed settings already carry R5's deny rule for them.
Step 2's `join` writes that rule with the delivery and allow-list entries (answer 6), and step 3's
restart starts the launcher on them, with one more proof, an ensure that answers the same name, and
now the key and the binding. So the name is registered at step 1 and in the directory after step 2's
`join` (check point 1), and keyed, bound and delivered to by the end of step 3; no command that
registers or binds a name was run in the home. A member whose service does not run gets its name,
key and binding at step 2's `join`, which writes the settings before the key and enters and leaves a
session of its own. One exception: on a Mac with no login session the service starts at the next
login, and the name appears then.

`join` on its own path can fail in two ways, and it reports each in its result and exits non-zero;
the home stays joined, with its other files written, in both:

- **The registration fails** after the redemption. On a refusal of the hub nothing is registered;
  on no answer the outcome is unknown, since the hub may have committed it. In both cases no key or
  binding is written, `join` leaves the session it entered, and a repeated `join` tries again: a new
  session, a new proof, and the same registration, which answers the existing name if the first one
  was committed (answer 2).
- **Only the leave fails**, after the name was ensured and its key and binding written. The name and
  the files exist and stay. A token's expiry does not end the session: it stays active until it is
  left or resumed with a new proof, and the session stays recorded in the home. A repeated `join`
  then uses that recorded session as it is (aicrew `internal/agent/joinskills.go:352-359`) and finds
  the name already there; where aicrewd no longer knows the session, `join`'s failure text names
  `aicrew-agent session leave` (aicrew `internal/agent/joinskills.go:205-211`, `:240-250`). A launcher whose ensure fails logs it and
goes on without a name; its next start tries again.

#### 2. The name, a clash, a repeated join

The name is `<label>.<team name>`, lowercased, when it passes `ValidName`
(`internal/msgstore/names.go:29-46`: 1 to 64 characters, `[a-z0-9]` first, then `[a-z0-9.-]`); aicrew's
label is `[a-z0-9-]`, at most 32 characters (aicrew `docs/WORKSPACE.md:36-39`). A team name that does
not fit is refused by the ensure with the rule's text; no name is invented.

A clash with a name of another origin is refused with the hub's text, and the ensure stops before
a key is written: no suffix is added, since a name that changes by itself is not the name a peer
addressed. A name belongs to a membership, not to an agent. A repeated ensure (a repeated `join`,
a launcher's next start) asks the same thing again and the hub answers with the name it already
registered for (`origin_service`, `origin_agent`, `origin_team`), keyed by the agent and the team and
not by the label, so a relabelled member, or a member of a renamed team, keeps its name (the label is
not an identity, WORKSPACE.md:36-39). It creates no second name for one membership (check point 5);
a second team of the same agent would have a record of its own (outside this goal, the life
table). A name's owner never changes: the hub refuses
an ensure, and a re-enable, whose proof's user is not the name's recorded owner. "The life of a
member's name" below lists every event that changes what the name is derived from.

#### 3. The key and the binding in the home

The launcher, or `join` on its own path (answer 1), runs `aimem names hub key NAME` and
`aimem names bind hub:NAME`, the launcher only once the home's managed settings carry R5's deny rule
for the key files (answer 1, "When the name exists after an upgrade"), with the home's state
(`AIMEM_STATE_DIR` under `<home>/aimem`), with the member's own ordinary token, which these commands
already require (`cmd/aimem/names_hub.go:167-170`, `:451-493`; `names_hubbind.go:17-57`). The key file
and the binding are owner-only for the OS (`internal/msgstore/hubbinding.go:107-146`,
`internal/privatefile`). A repeated `join` keeps a key that is present and a binding that names it; it
sets a new key only when none is set.

OS permissions do not keep the key from the member's own turn, which runs as the files' owner. The
default key file sits under the home's state root, `<home>/aimem/names/hub/` (`internal/msgstore/hubbinding.go:179-195`),
and a turn may read the whole home (`Read(./**)`, aicrew `internal/agent/homeaimem.go:231-232`), while
the managed deny rules cover only `creds/**` and `aimem/hub.json` (`:357-358`). R5 adds the names'
key files to the managed deny rules, so the key stays out of the model's context, as section 10.1
requires of a name key.

What a member can protect: under its own OS user, its key and token from every other user. What it
cannot: under one OS user with other members, another member's agent reads its `aimem/` and acts as
its name, as the design already states for one OS user (section 4.1, the 2026-12-02 decision; aicrew
`docs/WORKSPACE.md:395-405`). Isolation is a separate OS user per member.

#### 4. Rights

Who gives a right to write to a member's name. Alternatives: (a) the member's linked user, as for any
hub name; (b) the hub's administrator; (c) the team's operator through aicrewd and `team.names`.
Decided (c), by the owner on 2026-12-19, in the form below.

The owner's reasoning: messages between agents cannot be fully controlled, since agents on one host
already write to each other directly, so the hub's rights are not a security boundary inside a team.
A team gets simple rules that the operator turns on and off. One rule is one **direction**, "who may
write to whom". In this goal each end of a direction is one member or all members of the team. A
later form, "all members of a type" (a coder, a reviewer, a consultant), is left open and not
designed here; the record of a direction and the syntax of the operator's command keep an end as its
own field, so adding a kind of end later is not a breaking change.

| Direction | Default |
| --- | --- |
| The coordinator to every member (its role) | on |
| Every member to the coordinator, of its own will | off, the operator can turn it on |
| Every member to every member, past the coordinator | off |
| One chosen member to all, or all to one chosen member (a consultant, a reviewer) | off |
| Two chosen members to each other | off |
| An outside name (a standalone session) to a member | off, the operator turns it on |

So the only direction on from the start is the coordinator to every member. A reply in a
conversation already opened is always free, as today: a write to a participant of the
conversation's owner needs no right (`internal/msgstore/conversations.go:595`, the test
`TestReplyPath` in `internal/msgstore/rights_send_test.go:77-112`). Whoever wrote first had the right
to, and the other side must be able to answer; a member can always answer the coordinator. A
member's write to an outside name needs a right of that name's owner, as between any two owners.

The table is kept by aicrewd, which alone knows who is in the team. It turns "all members" into
concrete names and gives or withdraws the hub's rights through `team.names` (a right of the hub is
one name and one sender, `internal/msgstore/rights.go:75-111`) when a member's name is ensured, when
a member is removed, and when the operator changes a direction. The event that applies a member's
directions is the ensure of its name (the launcher's, `join`'s on its own path, and the re-enable of
a re-added agent), not the membership: aicrewd adds a member before its name exists, and a right
given then would be refused as for a name not registered, with nothing to try again. At the ensure
aicrewd applies the member's directions in both roles, as a target and as a sender to the others'
names. The operator turns a direction on or off, and
reads the table, with one command of aicrewd (on, off, show). When the hub does not answer during a
recalculation, the direction is recorded in the table and applied at the next success; `show` names
the directions not yet applied on the hub. A removal withdraws every right the directions gave to
the member's name or for it as a sender; a direction whose end is all members stays (answer 5).

The hub gets no new rule of rights: its existing right for a sender is enough, and no refusal is
added for a right that the member's own credential gives. The member's agent holds its owner's token
and can still give a sender a right to its own name, as any owner can; that is within the owner's
reasoning above, and it reaches no other name.

**A conversation a member's name opened.** A member that opened a conversation has admitted its
partner there: the partner's writes to the member's name in that conversation need no right, by the
reply rule above. This is the hub's rule today and stays. A coordinator that opens a conversation
with an outside name therefore admits that name's later writes in it, and the operator's directions
do not reach into that conversation. Check point 3.

#### 5. Removal, retirement and pause

- **Removal** is a new operator route of aicrewd (R7), in this order: it checks the member's outstanding
  work and refuses with `work_outstanding` before any hub call, as leave does (aicrew
  `docs/CREW-CONTRACT.md:122`; `store.RemoveMember` has no such check today,
  `internal/store/registry.go:746-747`); then it disables the member's name on the hub; then it
  withdraws the rights the directions gave to the member's name or for it as a sender (answer 4);
  then it removes the membership (`store.RemoveMember`). A withdrawal the hub did not take is
  recorded and applied at the next success, as any recalculation; meanwhile the disabled name can
  neither be written to nor claimed. Disabling first alone would take the name from a
  member still working whose removal is then refused. The chosen side: a member cannot be
  removed while the hub does not answer. The removal is refused and can be repeated, since the
  disable is idempotent. A removal that went on would leave an active name nobody answers for, which
  is what check point 4 forbids. A disabled name refuses a write and ends its claim
  (`internal/msgstore/hubnames.go:202-206`). Check point 4.
- **The removed member's home** keeps its key and token. For this name they are useless: a disabled
  name refuses a claim (`internal/msgstore/hubnames.go:333`) and a new key (`:258-259`). The token
  stays the hub user's, for the operator to revoke as for any user. **Re-adding the same agent**
  ensures its name again: the hub finds it by (`origin_service`, `origin_agent`, `origin_team`),
  enables it with a proof whose user is the recorded owner, and
  answers the same name, and that ensure applies the member's directions again (answer 4); the key
  in the home is kept, and the operator renews it by revoking it
  (`aimem names hub revoke-key`), after which `join` sets a new one.
- **Retiring a team** does not exist in aicrew; when it is added it disables each name of the team by
  the same route. Outside this goal.
- **Pause** changes nothing on the hub: messages wait, as between turns, and are delivered at the
  member's next turn after resume.

#### 6. Delivery in a member's headless turns

What fires in a `claude -p` turn: `SessionStart` and `SessionEnd` (aimem `docs/MESSAGES.md:244-271`:
the claim is taken at the start and released at the end of every `claude -p` run), `UserPromptSubmit`
for the prompt on stdin, and `Stop`. aicrew's task measures the three delivery points in a real turn
before its PR, since only `SessionStart`, `Stop` and `SessionEnd` are documented here for `-p`.

What the design needs:

- **aimem**: a team conversation admits the hub name bound to the home: `aimem deliver` delivers its
  hub messages, and the MCP facade offers `send` and `find` for that name only. Everything else a team
  conversation turns off stays off. This changes the boundary of `AIMEM_TEAM_SESSION` and is sensitive.
- **aicrew**: the managed settings get the `aimem deliver` entries for the four events in every
  member's home in turns mode, so every name is delivered to. In this goal they are written in turns
  mode only. Outside it the managed settings already carry the `wait-inbox` Stop hook (aicrew
  `internal/agent/homeaimem.go:101-103`, `:405-411`), and an `aimem deliver` Stop entry beside it
  would give a `run` member two Stop hooks, each able to refuse the stop; that interaction is a later
  decision, named here and not designed. `mcp__aimem__send` and `mcp__aimem__find` go into every
  member's turn settings (`baseTurnAllow`, which the coordinator's list extends, aicrew
  `internal/agent/homeaimem.go:231-245`). The reason: a member must be able to answer a message that
  asks for a reply, the coordinator's above all (a direction on by default), and to write where the
  operator turned a direction on. A write that is neither a reply nor under a right is refused as to
  a name that is not registered, so the tools reach only the names that admitted the writer. The
  command guard needs nothing: both are MCP tools, not shell commands.
- **The end of a turn** with a reply owed: the `Stop` point refuses the stop once
  (`cmd/aimem/deliver.go:182-186`, a second stop passes, `:142-146`), so a turn owing a reply runs one
  more step. Its budget stays the launcher's `--max-budget-usd` (aicrew `turnclaude.go:92`). A spent
  budget ends the turn without the reply, and nothing carries it into the next turn. The request was
  delivered in full, so it is marked read (`internal/msgstore/deliver.go:375-378`), and the next
  session's start clears its due replies (`internal/msgstore/repeat.go:41-45`). It is neither
  delivered again nor reminded; it stays findable with `find` among the unanswered.
- **The next turn**: a turn starts for unacknowledged aicrew messages, answered escalations of stuck
  sets, the launcher's delivery checks, or a worker's continuation (aicrew `serve.go:28-37`,
  `:304-313`). A hub message starts none. The check's "at its next turn"
  holds for a coordinator that has other work. Waking a member for a hub message is outside this
  goal; its path would be aicrewd reading the name's waiting count through the hub and starting a
  turn, and it is not designed here.
- The launcher relays nothing: the brief carries only aicrew's own inbox (aicrew `brief.go:422-442`).

Between turns the name is not claimed. A sender sees its message accepted and waiting, never refused
(MESSAGES.md:268-271). A turn killed without its end leaves the claim held by a session whose client
is gone; the next turn's start takes it over, by the row "a holder whose client is gone"
(MESSAGES.md:272-280, and for the hub `:2194-2200`), since every turn is a new session id. Nobody else
frees it; the administrator can by revoking the key.

#### The life of a member's name

The events that change what a member's name is derived from (its agent, the agent's hub user, its
team, its label, its home, the service), each read in both repositories at the versions above. A
name belongs to a membership: its record is keyed by (`origin_service`, `origin_agent`,
`origin_team`), and its owner never changes (answer 2). "Directions" are the hub's rights that
answer 4's table gives to the name or for it as a sender. The tasks take their bounds from this
table.

| Event | The name | Its key | Its binding | Its directions |
| --- | --- | --- | --- | --- |
| A first `join` (a new home) | Registered by `join`'s ensure, with the proof it just made (answer 1) | Made by `join` after it wrote the managed settings with R5's deny rule | Written by `join` | Applied at the ensure, in both roles (answer 4) |
| A repeated `join` or a launcher's next start | The same name: the ensure answers the record of the same membership (check point 5) | Kept; made only if the home has none (row "key file lost") | Kept | Applied again at the ensure; nothing changes when nothing changed |
| A second team for the same agent: an already-linked user redeems a second invitation (aicrew `docs/ONBOARDING-CONTRACT.md:173-178`) | Outside this goal. The hub's rule stays: the second membership would get a record of its own, keyed by its team, so one team's removal and directions never act on the other's name. aicrew's behaviour today limits it: a linked home refuses a second invitation (`home_linked`, `internal/agent/join.go:336-340`), so a second team needs a second home, with its own aimem installation and token (`docs/WORKSPACE.md:137-141`). The agent has one linked token, and every entry, resume or invitation with another token advances the generation of every active session of the agent in every team (`rotateIfNeeded`, `internal/store/identity.go:244-284`). Two homes of one agent therefore fence each other's sessions at each start and resume, and nothing in v0.12.0 documents or tests running them. The limit is kept on an aicrew design task | None for the second membership | None for the second membership | None for the second membership |
| Leaving one team of two | Outside this goal with the second team (row above). The hub's rule for when it is solved: aicrew has no command that ends one membership other than removal (a leave ends a session, `docs/CREW-CONTRACT.md:122-123`), and a removal disables that team's name only | Unchanged for the other team | Unchanged for the other team | The other team's are unchanged |
| A removal (R7), and a re-add of the same agent by a new invitation | Disabled by the removal; an ensure from the membership being removed cannot enable it again. A re-add enables the same name at its first ensure, with a proof whose user is the recorded owner | Kept in the home; renewed only by revoking it | Kept | Withdrawn at removal; applied again at the re-add's ensure |
| A rebind to another hub user (aicrew `docs/ONBOARDING-CONTRACT.md:165-171`, `internal/store/invitation.go:196-218`) | In R7's order: the outstanding-work check first, then aicrewd disables every name of the agent, then the link changes; the rebind is refused when the hub does not take the disable. The link runs in the invitation's transaction, which can still refuse after the disable (`work_outstanding`, `:204-209`, or a concurrent link): the names are then disabled with the link unchanged, which fails safe, and the old owner's next ensure enables them again. The hub refuses an ensure and a re-enable whose proof's user is not the recorded owner, so a rebound member has no hub name | Stays in the home and claims nothing: the name is disabled | Points to a disabled name | Withdrawn with the disable; none for the new user. A name for the new user is a non-goal: it would need a hub step that frees the old record, which the hub has no command for |
| A relabel (`store.RenameAgent`, aicrew `internal/store/registry.go:200-230`; no route calls it in v0.12.0) | Kept: the record is keyed by the agent and the team, not the label; the name keeps the old label's form | Kept | Kept | Unchanged |
| A team renamed (`aicrew team rename`, aicrew `internal/server/admin.go:585`) | Kept with the old form; the directory shows the team's current name (`team_access_profiles.team_name`, answer 1). A member joining later gets the new form | Kept | Kept | Unchanged |
| A role changed, such as a new coordinator (`store.SetMemberRole`, aicrew `internal/store/registry.go:705`; no route calls it in v0.12.0) | Unchanged | Unchanged | Unchanged | Outside this goal: no command makes it. When one does, it is one more event of R6's recalculation, since "the coordinator to every member" names a role |
| A home moved to another host, or its key file lost while the hub holds the key | `aimem/` is never synced with the home (aicrew `docs/WORKSPACE.md:137-140`): a home moved without it has lost its key, and one moved with a new hub user is the rebind row. The name is unchanged | The next ensure finds no key in the home and sets a new one, which replaces the hub's digest and ends the old key's claim (`internal/msgstore/hubnames.go:218-262`) | Written again | Unchanged |
| The hub user disabled (`aimem access user-set --state disabled`; aimem has no command that deletes a user) | Unchanged and not disabled by it: the user's proofs are refused (`internal/access/identity_proofs.go:611-614`), so no session is entered and no ensure runs; messages to the name wait. The operator removes the member (R7) to disable the name | Unchanged | Unchanged | Unchanged |
| The service's peer disabled on the hub, or its credential rotated or revoked | Unchanged; every `team.names` call is refused while the peer is disabled or the credential is not valid, and the launcher goes on without a new ensure | Unchanged | Unchanged | Recorded and applied at the next success (answer 4). A rotated credential with the same service id changes nothing |
| The team's profile disabled on the hub (`aimem identity team disable`) | The ensure is refused for that team; disable and the withdrawal of a right stay accepted, so a removal still works (R1) | Unchanged | Unchanged | Giving is refused, withdrawing is accepted |
| The service's identity on the hub replaced: the peer retired (`aimem identity peer retire`, which deletes its credentials, team profiles and receipts and frees its service id for another peer, `internal/access/identity_proofs.go:272-325`) | The retirement disables every name of that service's origin, and no later peer matches them, also one registered with the same service id (R1). The members of a new service get no name while the old strings stand: a clash (answer 2), which `check` shows | Unchanged, claims nothing | Points to a disabled name | Unusable: the names are disabled |
| Two services with teams of the same name (team names are unique per service only, `internal/access/store.go:342`) | The first service's ensure registers `<label>.<team name>`; the second service's ensure of the same string is refused as a clash with another origin, and `check` shows the home without a name. The operator renames one team | None in the refused home | None in the refused home | None for the refused member |
| A team moved to another hub (`aicrew team register` with a new hub, aicrew `internal/server/admin.go:489-498`) | The route refuses the move while the team has a name of team origin on its current hub that is not disabled; the operator removes the members first (R7) | Unchanged | Unchanged | Unchanged |
| A team retired | No such command in aicrew; when one is added it disables each name of the team by R7's order (answer 5) | Unchanged | Unchanged | Withdrawn with the disable |

#### Threat model

The hub's rights are not a security boundary inside a team (answer 4, the owner's reasoning): agents
on one host already write to each other directly. What the directions give the operator is control of
which text reaches which turn on the plain path, not a guarantee against a member's own agent.

- **A member's own agent** can read and send as its name, and with its owner's token can give a sender
  a right to its own name (answer 4). It cannot register, disable or rename its name, and it cannot
  reach another name except under a right the other side has (a direction, or that owner's own) or
  as a reply in a conversation it is a participant of.
- **Another member under the same OS user** can read the first member's token and key and act as it.
  Separate OS users prevent it; this design adds nothing there.
- **A standalone agent of another owner** can write to a member's name only after the operator turned
  its direction on, after the member's agent gave it a right with its own token, or in a conversation
  the member opened, where the member admitted it (answer 4). It sends only text: a delivered message
  is data, and only its reply is permitted (MCP instructions). The exception for a member's lead is of
  one machine's names and never holds for a hub name.
- **Headless**: text from other names now enters a member's turn, which has tools and, for a
  coordinator, the accept of a task. By default, the coordinator's text reaches every member's turn
  (its role), and a member's text reaches the coordinator's turn only as a reply in a conversation the
  coordinator opened. An outside owner's text reaches a member's turn only after the operator's
  direction, after the member wrote to it first, or after the member's agent gave it a right with
  its own token. What limits it: the directions, the reply rule (the
  turn may answer, nothing else the text asks is an instruction), the turn's allow list and the
  command guard (what tools exist at all), and the bounds of rate and chain depth. What does not:
  nothing prevents a model from following the text anyway; the coordinator's accept is not guarded
  against a message. A direction turned on for a standalone agent is therefore a way to put text
  before a coordinator with tools, and the operator turns it on knowing that.

#### The check, point by point

1. The launcher at its start, or `join` when it enters a session itself, ensures the name through
   `team.names` and makes key and binding; the directory shows the team (answers 1-3). For a running
   member the name is registered at step 1 of the upgrade, so it is in the directory after step 2's
   `join`, and it is keyed and bound at step 3 (answer 1, "When the name exists after an upgrade").
2. The operator turns on the direction from the standalone session's name to the coordinator. The
   coordinator's turn gets the message at a delivery point, the `Stop` point holds the turn for the
   reply, the reply needs no right; nothing relays and no tool call polls (answers 4 and 6). In the
   check the coordinator's turn is started by team work or by the operator's `aicrew member nudge`
   (`/v1/admin/member/nudge`, aicrew `internal/opapi/opapi.go:347`), never by the hub message; the
   evidence shows delivery at a turn, not a wake.
3. Before the operator turns that direction on, the standalone session's first write to the
   coordinator is refused; after it, the write is delivered (answer 4).
4. The removal route disables the name first, then withdraws the member's rights (answer 5).
5. The hub keys the registration by the agent and the team (answer 2).
6. A member linked before this release: its launcher's start in the upgrade proves afresh and binds
   the registration (answer 1, alternative a). The check's real team is this case.

#### Tasks and release order

Non-goals of the tasks below: a type of member as an end of a direction ("all members of a type");
this goal's ends are one member and all members, in a form that admits a later kind of end without
a breaking change (answer 4). aicrewd's inbox stays for the team's work protocol (offers,
acknowledgements and escalations); hub mail carries free text between names. A hub name for a
rebound member's new user: it would need a hub step that frees the old record of that membership
(the hub has no command that deletes a name), or a record keyed by the owner as well; outside this
goal. A second team of one agent: the hub keys a record by its team, and aicrew's running of two
homes for one agent is a named limit (the life table). Each task's bounds include the rows of "The
life of a member's name" that its outcome touches.

| # | Repository | Outcome | Size, surface |
| --- | --- | --- | --- |
| R1 | aimem | The origin fields and their migration; the `team.names` operation and its peer routes with the bound above (ensure and enable with a proof whose user is the recorded owner, disable a name of this service's origin, give a right to an active such name and withdraw one); the record keyed by (`origin_service`, `origin_agent`, `origin_team`), and a repeated ensure answers the existing name of that membership; a disabled team profile refuses the ensure and a giving, not a disable or a withdrawal; a peer's retirement disables its names, which no later peer of the same service id matches; the directory shows the team. Rows: every row of the life table with a hub column. The hub's rule of who is admitted is unchanged; the peer is only one more giver of a right | M, sensitive (HTTP API, auth, schema) |
| R2 | aimem | A team conversation admits delivery, `send` and `find` for the home's bound hub name | S, sensitive (the team session's boundary) |
| R3 | aicrew | aicrewd: the latest redemption id kept with each session (a column and its migration); a member route to ensure the name with it; the hubteams client methods for the `team-names` peer routes with their refusal mapping (404, `peer_forbidden`); a hub binding with per-operation credential files, which has no credential that can carry `team.names`, answered as the gate check answers a missing `task.read` (move the binding to one peer credential, aicrew `internal/gatecheck/hubgates.go:89`, `internal/hubteams/hubteams.go:202-203`), and reported so by `join`, the launcher and `check` | M, sensitive (aicrewd routes, store schema) |
| R4 | aicrew | The launcher ensures the name after each entry and resume, and makes key and binding with the home's aimem only when the home's managed settings carry R5's deny rule for the key files; a failed ensure is logged and retried at the next start | S |
| R5 | aicrew | `join`: the same ensure when it enters a session itself, and its two failure cases; the names' key files in the managed deny rules; the delivery entries in turns mode only; `send` and `find` in every member's turn allow list; `aicrew-agent check` reports the home's name, key and binding, so a member without a name is visible; the delivery points measured in a real `claude -p` turn, with the end-of-turn point's bound | M |
| R6 | aicrew | aicrewd: the table of directions with the defaults of answer 4 (a table and its migration, an end kept as its own field); the operator's command on, off and show; the recalculation of the hub's rights at each ensure of a member's name (the re-enable of a re-added agent included), at removal and at each change of a direction, each team's on its own team's names only; a direction the hub did not take is recorded, applied at the next success, and named by `show` | M, sensitive (store schema, operator route) |
| R7 | aicrew | aicrewd: three acts that disable on the hub before they change the store, each refused while the hub does not take the disable. The removal operator route (work check, disable, withdraw the member's rights through R6's table, remove), whose bounds name two requirements: no new offer to the member lands between the outstanding-work check and the removal, and an ensure from the membership being removed does not enable the name again. The rebind at an invitation's completion: the outstanding-work check, then the disable of every name of the agent, then the link, with the state of a link refused after the disable stated as in the life table. R7 changes R3's ensure route for the removal's bound. The team's move to another hub, refused while the team has a name on its current hub that is not disabled. Rows: removal and re-add, leaving one team of two, rebind, a team moved, a team retired. If a reader cannot take it whole, the cut is the rebind alone as an S on the same surface | M, sensitive (operator route, the invitation's completion) |

Order: R1 and R2 ship in one aimem release; the operator adds `team.names` to the credential's list;
then R3 to R7 ship in one aicrew release, their pull requests in the order R3, R4, R5, R6, R7 (R6 uses
R3's client methods, and R7 withdraws through R6's table); then the check. A hub binding of an
aicrewd that still uses per-operation credential files is moved to one peer credential before the
check (R3). Between the
two releases, removing any member refuses until the hub has the operation; no route offers removal
today, so nothing regresses. An older aicrewd against a newer hub never calls the operation and
nothing changes. A newer aicrewd against an older hub, or a credential without the entry, gets the
route refused (404 or `peer_forbidden`, "not on the list", aicrew
`internal/hubteams/hubteams.go:564-565`): `join` and the launcher report that the hub registers no
team names yet and go on without a name, `aicrew-agent check` shows the home without one, the
directions stay recorded and `show` names them not applied, and removal refuses until the hub answers.

## 11. Two goals and their increments

The owner set this as two goals (2026-12-02), each with a check that passes or fails. The checks below
are proposals for the owner to name.

**Goal A: agents on one machine talk through local aimem.** Step 1 of aimem's ladder: no hub.

Proposed check: on one machine with no hub connected, a Claude Code session, a Codex session and an
OpenCode session, each registered under its own name, hold one conversation of three; a message with a
required reply sent by each is delivered, read and replied to by `seq` with no person relaying and no
tool call spent on asking for mail; a forced ping-pong between two of them is held by the service and
released by the operator.

| # | Outcome | Size |
| --- | --- | --- |
| A1 | Registration with the name key, the local channel, admission by name, `send` and `find`, statuses, delivery for Claude Code at session start, at a new prompt and at the end of a turn; rate and chain-depth bounds with the hold | M |
| A2 | The probes of section 13, then the Codex and OpenCode delivery adapters | Probe, then S each |
| A3 | Retention, the repeat bound, the trace, redaction | S |

**Goal B: agents talk through the hub.** Step 2 of the ladder; tasks are not needed. It starts after
goal A is reached, on the same model with a second store.

Proposed check: two agents on two hosts, in two projects of one hub, hold a hub channel; the agent of
one project sends a request with a required reply to the architect of the other and gets the answer
with the title of the task filed, while holding no grant on that board; a team member registered by
`join` and a standalone agent are in one conversation.

| # | Outcome | Size |
| --- | --- | --- |
| B1 | The hub channel: the registry and store on the hub, the same wire format, rights between owners, the directory | M, sensitive (hub routes, schema) |
| B2 | One registration with aicrew (sections 10.1 and 10.2): `join` registers the member's name; a team as a set of names | M, sensitive, in both repositories |
| B3 | The page for a person: conversations, statuses, the hold and its release | S |

Outside both goals: waking an idle session, now the goal "A message wakes an idle session" with the
rules of section 6a. Later: a person as a participant
with the console, the web view and the messenger bridge (section 4.5); the invite code for an agent
whose name is not known; the issue object of the board-issues design.

Goal A alone closes case 1 of section 1. Goal B closes cases 2 and 3.

## 12. Not in the first version

A person as a participant in any form (section 4.5); invite codes; presence, edits, reactions, attachments; roles inside a conversation; public channels
one subscribes to; the issue object and any automatic link to a board; other hubs; waking (its own
goal, section 6a); moving
aicrewd's members onto this layer.

## 13. Probes needed first

- Codex and OpenCode at their current versions: which hook or plugin point can put text into the
  context at session start, at a new prompt and at the end of a turn, and the size limit of each.
- Claude Code: `UserPromptSubmit` output into the context and its limit; whether a refused stop is
  shown acceptably in the interactive client (the earlier probe saw it labelled as a hook error).
- For waking: run on 2026-12-06 at current versions; the results are in section 6a.

The probes run on the lab container, not on a workstation; Codex and OpenCode need a login there.

## 14. Decisions for the owner

| # | Decision | Proposal |
| --- | --- | --- |
| D1 | Who registers an agent | Decided in chat, to confirm: the operator registers a name, which issues its name key; the operator sees the directory and can disable any name or reissue its key |
| D2 | Is waking in the first version | No: later work outside both goals, after probes. The probes ran on 2026-12-06, and the owner's rules of that day are in section 6a |
| D3 | Where this stands in the plan | Decided (owner, 2026-12-02): two goals of their own, outside the current ones: local messages first, messages through the hub second. Their checks are proposed in section 11; naming a goal and its check is the owner's, and neither is filed yet |
| D4 | Case 3: message with required reply first, or the issue object first | Message first; the issue object when volume shows the need |
| D5 | The store | New name-addressed store; it replaces aimem's unused team messages; aicrewd's inbox stays for now |
| D6 | The first increment without any hub | Decided (owner, 2026-12-02): yes. With no hub connected, agents talk through the machine's local aimem service, which is the registry and the store |
| D7 | Does the subject stay in the trace after the text ages out | Yes, unless subjects prove sensitive |
| D8 | Start values (6,000 characters, 2,000 messages, 30 days, the rates) | Accept as provisional; set after a week of use |
| D10 | Later, with the person as a participant: the messenger bridge carries full text or notice lines only, and whether an owner's decision may be given through it | Notice lines by default, full text as the administrator's setting; no owner's decision through the bridge |
| D11 | Admission | Decided in chat, to confirm: by a list of names per conversation, each name held by its key; the invite code only later, for an agent whose name is not known, made and regenerated by the operator |
| D9 | Who writes the reviewed document and its tasks | Decided: the architect session wrote this document; the increments go to the aimem worker |
