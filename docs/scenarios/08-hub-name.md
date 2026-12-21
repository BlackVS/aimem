# 08. A checkout bound to a hub name

This card is the operator's path of [MESSAGES.md](../MESSAGES.md), "A
session on a hub name": the hub's administrator registers a hub name for a
hub user, the owner sets its key on the agent's machine with the hub user
token stored there, and the checkout is bound to the name. A session in
that checkout then claims the name, gets its messages at its delivery
points and sends and finds messages through the hub; the suite has no
standard input to drive a session's hooks, so the claim and the delivery
are covered by the tests of `cmd/aimem` (`TestHubChannelEndToEnd`, and
`TestHubChannelExchange` with two state roots and the hook forms of
Claude Code and Codex), as is the refusal of one name bound in both
registries, since a card's step expects a command to succeed. This card
covers every other command an operator types.

Tier: on demand.

## Preconditions

- The hub and the workstation as in [card 00](00-fixture.md), the hub
  listening on its own TLS listener.
- `<admin-token-file>` holds the hub's admin credential, readable by its
  owner only.
- `<task-token-file>` does not exist yet: step 2 writes it.

## Steps

### 1. The hub user is added (hub)

The hub name belongs to this user.

```sh
aimem access user-add --user-name <user>
```

```text
"name": "<user>"
```

### 2. The user's token is issued into a private file (hub)

The owner's commands and the sessions' claims present it.

```sh
aimem access token-issue-user --user-name <user> --label <machine> \
  --expires <expires> --output <task-token-file>
```

```text
"scope": "user"
```

### 3. The administrator registers the hub name (hub)

The name is registered for the user, and for the client its sessions run in.

```sh
aimem names hub register w1 --owner <user> --client claude-code --role worker \
  --hub <hub-url> --admin-token-file <admin-token-file> --hub-ca-file <ca-file>
```

```text
registered hub:w1 for the hub user
aimem names hub key w1
```

### 4. The workstation adds the hub (workstation)

The hub is configured with its CA, so every call to it verifies the certificate.

```sh
aimem hub add <hub-name> <hub-url> --token-file <token-file> --ca-file <ca-file>
```

```text
hub "<hub-name>" configured
```

### 5. The owner's token is stored for the hub (workstation)

Only the local service reads it when it claims the name.

```sh
aimem hub task-token <hub-name> --token-file <task-token-file>
```

```text
task credential stored for hub "<hub-name>"
```

### 6. The owner sets the name's key (workstation)

The key is written on this machine; only its digest goes to the hub.

```sh
aimem names hub key w1
```

```text
key file:
```

### 7. The checkout is bound to the hub name (workstation)

The binding names the hub and the key file; it holds no secret.

```sh
aimem names bind hub:w1
```

```text
to hub:w1 on the hub <hub-name>
Messages through the hub arrive by themselves at a session's start, a new prompt and the end of a turn.
```

### 8. The owner reads the name (workstation)

The hub shows its owner, its key and no claim yet.

```sh
aimem names hub show w1
```

```text
key_reissued
```

### 9. The binding is removed (workstation)

The checkout's sessions no longer claim the name.

```sh
aimem names unbind hub:w1
```

```text
this checkout has no hub name binding now
```
