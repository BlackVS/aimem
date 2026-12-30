# AIForge identity proof and introspection wire contract, version 1

Status: reviewed contract (task E2). E3a implements the ledger and E3b serves the proof, redemption and peer-management routes over TLS terminated by the hub; see [E3 implementation boundary](#e3-implementation-boundary). E4a adds the introspection client, and E4b serves the approved team-mode reads through the verifier; see [E4 implementation boundary](#e4-implementation-boundary). **There is no MCP tool, and no team-mode write.** The contract fixtures live in `docs/fixtures/identity-v1/`; the live `internal/server/openapi.json` describes the served routes.

This contract freezes the wire for the one-time identity proof and the online session introspection defined by the merged [identity and context contract](DESIGN-AIFORGE-CONTEXT.md). It composes with the [enrollment contract](DESIGN-AIFORGE-ENROLLMENT.md) (D1) and with aicrew `main` at [daebc43](https://github.com/BlackVS/aicrew/tree/daebc43018447bbc426d2a668a5bcc42f7391d7a). That aicrew commit covers its onboarding contract, its crew contract and the `store.Verifier` interface in `internal/store/identity.go`. If a parent contract disagrees with this document, the parent wins. Updated 2026-09-26.

## Approved operator decisions

The owner approved these decisions on task E2, recorded in comments seq161 and seq162. They are design decisions, not implementation authorization.

1. **Peer authentication uses service bearer credentials over TLS.** Each direction has its own credential, bound to one peer and one permitted operation. The receiving service stores only a digest, and the sending service protects the bearer at rest. Each credential can be revoked and rotated independently and never appears in logs. The caller verifies the server's TLS identity against the registered trust binding: a CA-backed DNS name or a pinned SHA-256 public key. Plain HTTP, trust on first use and disabled verification are refused. A service credential cannot enroll users, issue agent tokens, grant project access or act as an agent. It never replaces the user, session, generation or grant checks.
2. **The hub admin registers the peer, with audit.** The existing aimem hub admin role registers the aicrew peer through an explicit operation. The registration binds the service ID, the allowed hub (this hub), the permitted operations, the introspection endpoint and the TLS trust binding. Registration, change, rotation and revocation are audited, and the audit never records a secret. The pilot allows one aicrew service per hub. Aicrew's operator registers aimem's introspection credential on the aicrew side independently. Registering a peer grants no project access and no enrollment authority.
3. **Any enabled user token may request a proof receipt.** The token must be valid, unexpired, unrevoked and user-scoped, and its user must be enabled. Project-scoped, read-only, legacy, admin and checkpoint tokens are refused. The client requests the receipt explicitly for one registered peer and one challenge, and only that peer can redeem it. Redemption discloses to that peer only the hub ID, user ID, token ID and token state. A proof establishes identity only. It grants no membership, role or resource access. Neither the receipt nor the peer ever receives the bearer.
4. **Aicrew issues a separate session handle for aimem.** Aicrew issues a distinct random handle scoped to aimem, which the client stores and refreshes automatically as session state. The user never configures it. The handle is bound to the exact aimem hub, the aicrew service, the agent identity, the session and the generation. Aicrew rejects it on every endpoint where an agent acts, and aimem forwards it only on the authenticated introspection call. This design limits the authority that crosses between the services. It does not make a fully compromised aimem service safe.

## Version, encoding and secrets

The protocol is `identity.v1`. HTTP carries the version in `X-Aimem-Identity-Version: 1`. identity.v1 is HTTP-only and has no MCP tool. A missing or unsupported version fails with `unsupported_version` and changes nothing. Introspection is the one identity.v1 call that aicrew receives, and it carries the version in two places: the `X-Aimem-Identity-Version` header and the body field `version`. Both are required and must both be `1`. When either is missing or unsupported, or when the two disagree, aicrew answers `400` with `unsupported_version` and evaluates nothing, so it never reports a handle as active on such a request. Aimem treats that refusal like any other failed introspection. The team operation fails with `context_unavailable` and nothing is applied, and the peer audit records a version mismatch. An introspection reply carries no version. Bodies are UTF-8 JSON, IDs are stable opaque strings, and timestamps are RFC 3339 UTC. A generation is a positive decimal string, which avoids JSON integer precision loss.

| Secret | Format | Lifetime | Stored by |
| --- | --- | --- | --- |
| Proof receipt | `amr1_` followed by 43 base64url characters (256 random bits) | At most 60 s | Aimem, as a SHA-256 digest only |
| Aimem-scoped session handle | `acs1_` followed by 43 base64url characters (256 random bits) | At most 15 min | Aicrew, as a digest only. The client keeps it in protected session state. |
| Aicrew→aimem redemption credential | Issued by aimem as a peer token | Until rotated or revoked | Aimem stores a digest. Aicrew keeps the bearer in protected storage. |
| Aimem→aicrew introspection credential | Issued by aicrew | Until rotated or revoked | Aicrew stores a digest. Aimem keeps the bearer in protected storage. |

No response body, audit record, log line, task, fixture evidence or error message contains any of these secrets, an individual bearer or a D1 enrollment subcode. A secret may appear only in the locations listed below. Every other location is forbidden, including responses, audit records, refusal envelopes and messages.

| Secret | Permitted locations |
| --- | --- |
| Individual bearer | `Authorization` header of a proof request or a team-mode request |
| Proof receipt | The `receipt` field of the proof response, returned only to the credential holder who requested it, and the `receipt` field of a redemption request |
| Aimem-scoped handle | The `X-Aimem-Team-Context` header of a team-mode request, and the `handle` field of an introspection request |
| Redemption credential | The `Authorization` header of a redemption request |
| Introspection credential | The `Authorization` header of an introspection request |

## 1. Proof receipt (agent → aimem)

`POST /v1/identity/proofs`. It is HTTP-only: **there is no MCP tool**, because the receipt is a secret that must never enter a model-visible tool result, transcript or log. The client bootstrap or aicrew client code that holds the individual credential calls this route directly. The caller authenticates with its individual aimem bearer. The body is `{peer_service_id, hub_id, challenge_id}`. The challenge ID comes from aicrew and is opaque to aimem: 1 to 128 characters from `[A-Za-z0-9._:-]`. Aimem cannot see the challenge's deadline and does not need it, because the receipt deadline is shorter.

Aimem runs these checks in order. It authenticates the bearer and checks decision 3. It requires `hub_id` to be this hub and `peer_service_id` to be an active registered peer on this hub. Any failure is a non-disclosing `peer_unknown`. It then applies the issuance bounds. On success it returns `200` with `{receipt, receipt_id, expires_at, binding: {hub_id, peer_service_id, challenge_id, user_id, token_id}}`. The binding contains only the caller's own IDs. The call has no request key, because a lost reply is recovered by requesting a new receipt, as the context contract prescribes. Each (token, peer, challenge) has at most one live unredeemed receipt, so a new request supersedes the old one. Aimem allows a new receipt for a challenge even after an earlier receipt was redeemed, because aicrew may have refused that completion afterwards. Issuance is rate-limited to 10 receipts per token per minute.

## 2. Receipt redemption (aicrew → aimem)

`POST /v1/identity/peers/{service_id}/redemptions`. This route is service-only and has no MCP tool. The caller authenticates with its aicrew redemption credential. `Idempotency-Key` carries aicrew's request key in encoded form: `k1_` followed by the unpadded base64url SHA-256 of the key's UTF-8 bytes, which is always 46 printable characters. Aicrew derives request keys such as `redeem:<challenge>:<key>`, and its completion key can be up to 128 bytes of any valid UTF-8, including spaces, non-ASCII characters and control characters. That domain cannot travel raw in an HTTP header, and a raw key could exceed any fixed header limit. The encoding covers every such key: identical keys always encode identically, and SHA-256 makes it infeasible for two different keys to share an encoding. The raw key never leaves aicrew. Aimem stores, compares and echoes only the encoded value. The body is `{hub_id, challenge_id, receipt}`. The path service ID must equal the authenticated peer, and the credential must permit `identity.redeem`.

In one transaction, aimem finds the receipt digest and checks that the receipt is unexpired, unredeemed and not superseded. The receipt must have been issued for this peer, for this `challenge_id` and on this `hub_id`. Aimem rechecks that the token is active, unrevoked and user-scoped and that its user is enabled. It then consumes the receipt and records the outcome under (peer, request key) together with a digest of the input. The response is `200` with `{redemption_id, request_key, replayed, peer_service_id, challenge_id, identity: {hub_id, user_id, token_id}, token_state: "active", redeemed_at}`. It contains no display name, grant, membership or bearer.

An identical retry with the same key and input returns the recorded result with `replayed: true`. Aimem rechecks the token state before answering. If the token has been revoked since the redemption, the retry is refused with `credential_inactive`. The same key with different input returns `idempotency_conflict`. If an identical request is still running, the retry waits up to 5 s and then returns `request_in_progress`, which is retryable. Aicrew bounds each redemption call to 10 s, which is shorter than its own 30-second in-flight wait. A timeout counts as a lost reply and is retried with the same key. A different key presented with a receipt that has already been redeemed returns `proof_invalid`, so a race between two keys has exactly one winner. Unknown, expired, superseded, already redeemed, wrong-peer, wrong-challenge and wrong-hub receipts all return the same `proof_invalid`, and the peer audit keeps the exact reason. Outcomes and receipt digests are kept for 15 minutes. That covers the 5-minute challenge, aicrew's 30-second in-flight wait and retry margin. After pruning, a replay returns `proof_invalid`, and aicrew recovers through a new receipt or a new challenge.

**Mapping to aicrew's `Verifier`.** `RedeemRequest.ChallengeID`, `HubID`, `Receipt` and `RequestKey` map to `challenge_id`, `hub_id`, `receipt` and the encoded `Idempotency-Key`. Aicrew's configured service ID fills the path. `VerifiedIdentity` is `identity`. Every refusal becomes a returned error, never a partial identity. Aicrew already checks that the identity is complete and that the hub matches the challenge. Retryable codes leave both stores unchanged.

## 3. Session introspection (aimem → aicrew)

`POST /v1/crew/introspect` on the peer. The registered endpoint is the full https URL of this route, as the fixtures show (`https://aicrew.example/v1/crew/introspect`); a registration whose path is anything else is not operational. Aicrew owns this route. Its crew-context implementation must adopt the route as specified here, or propose a reviewed v2. Aimem authenticates with its introspection credential and sends `{version: 1, hub_id, nonce, handle}`. The nonce is `n-` followed by 128 random bits in lowercase hex, fresh for each call. Aimem sends no expected user, token or team, so aicrew answers only from its own stored link and session state and cannot echo IDs that aimem supplied.

An active handle gets `200` with `{nonce, active: true, service_id, hub_id, identity: {user_id, token_id}, agent_id, team_id, role, session_id, generation, handle_expires_at}`. `role` is one of aicrew's member roles: `coordinator`, `worker` or `independent`. Every other state gets `200` with `{nonce, active: false}`: unknown, expired, superseded, ended, stopped, fenced by a generation change, bound to another hub, or presented with a handle of the wrong audience. That second reply carries no reason, so a probe cannot learn why a handle is inactive. Aicrew never returns a grant, a profile decision or another member's data.

The budget is one attempt of at most 2 s, covering connect, TLS and response. Aimem reads at most 16,384 bytes of the reply body. A longer reply is refused as `context_unavailable` without being parsed. There is no retry inside a request, and caller cancellation propagates. Aimem accepts a reply only if all of these hold:

- the TLS identity matches the registration;
- the nonce matches;
- `service_id` is the registered peer and `hub_id` is this hub;
- `handle_expires_at` is in the future;
- the generation is positive;
- `role` is one of the three roles, and every ID is present;
- `(service_id, team_id)` is linked to an access profile.

Any failure to reach, authenticate or parse the reply, or a reply that fails these checks, results in `context_unavailable` for team operations, with nothing applied. Two answers are about the session rather than the peer and give `context_stale`, whose next action is to revalidate through aicrew: `active: false`, and an active reply whose `handle_expires_at` the hub clock has already passed. The hub clock is authoritative, with no skew allowance; the handle refresh overlap absorbs ordinary drift. No allow decision is cached.

## 4. Team-mode request (client → aimem)

The client sends its individual bearer in `Authorization` and the aimem-scoped handle in `X-Aimem-Team-Context`. The local daemon attaches the handle from the connection's fixed context. It never takes the handle from a tool argument and never reads it from a global setting (E5). A request without the header is evaluated in personal mode and never calls aicrew. A request with the header is served only over TLS terminated by the hub (see the E4 implementation boundary). An operation that exists only in team mode is refused with `context_missing` instead. A handle on a connection bound to personal mode is `invalid_request`.

The verifier runs in the order the context contract sets:

1. Authenticate the bearer. A revoked or expired token, or a disabled user, gets `invalid_credential` before aicrew is contacted.
2. Introspect the handle.
3. Compare the reply with the authenticated caller. Aimem keeps the hub ID and user ID that the verified proof linked, and both must match exactly. A different user or hub gets `identity_mismatch`. The same user with a different token ID is a rotation the session has not caught up with yet. That gets `context_stale`, and the next action is re-proof through aicrew, which advances the generation and issues a new handle.
4. Evaluate only the linked profile's live grants, then role and reservation policy.

The audit records the actor, the mode, the service, the team, the session, the generation and the correlation ID, never the handle.

## Handle lifecycle

Aicrew issues the aimem-scoped handle together with its own client-side session state at session start, resume or re-proof. The client refreshes the handle through aicrew's session API before it expires. A refresh keeps the same session and generation. The previous handle then stays valid for at most 60 more seconds, never beyond its own expiry, so requests already in flight can finish. A generation change, rotation, role change, leave, removal or operator stop revokes every aimem-scoped handle of that session immediately. After that, introspection answers `active: false`. Replaying an old handle is harmless, because introspection gives the current answer.

## Refusals

Every refusal uses the context contract's envelope: `{code, message, active_mode, retryable, next_action, correlation_id}`. `active_mode` is omitted when revealing it would be unsafe. Since task 19f6 it may also carry two optional fields about the caller's own request. `denied_action` is the refused operation (`reservation.<op>`, `reservation.status`, `reservation.receipt`, or the route pattern, such as `POST /v1/projects/{p}/tasks`). `active_role` is the caller's own verified team role, once aicrew has vouched for the session. Neither names another actor, a project's contents or a secret. The `next_action` never tells a caller to switch to personal or broader credentials. In team mode, `credential_scope_forbidden` directs the caller to start the conversation through aicrew. HTTP status is fixed by v1.

| Code | Status | Retryable | Next action |
| --- | --- | --- | --- |
| `invalid_request`, `unsupported_version` | 400 | no | Correct the request or use a supported version. |
| `invalid_cursor` | 400 | no | Read the feed with the cursor this hub last returned to this peer, or without one. |
| `tls_required` | 403 | no | Connect to the hub's TLS listener with certificate verification. |
| `invalid_credential` | 401 | no | Renew or recover the individual credential through its authorized flow. |
| `peer_unauthenticated` | 401 | no | Operator checks the peer registration and credential. |
| `credential_scope_forbidden` | 403 | no | Use the installation's user-scoped individual credential. |
| `peer_unknown` | 403 | no | Verify the hub and aicrew service locators. |
| `peer_forbidden` | 403 | no | Operator checks the peer's permitted operations. |
| `proof_invalid` | 403 | no | Obtain a new receipt, or begin a new challenge. |
| `credential_inactive` | 403 | no | Recover the individual credential; do not link. |
| `identity_mismatch`, `identity_link_required`, `context_missing`, `context_stale` | 403 | no | Re-prove or resume through aicrew, and reconcile outstanding work. |
| `grant_denied`, `role_forbidden` | 403 | no | Request an authorized change, or use the role's permitted flow. |
| `team_operation_unsupported` | 403 | no | Use the aicrew flow for this work; team mode does not serve this operation. |
| `profile_disabled` | 403 | no | The operator re-enables the profile on the hub; aicrewd does not. |
| `not_found` | 404 | no | Register the team with `team.register`, or check the team ID. |
| `idempotency_conflict` | 409 | no | Investigate the changed input; never reuse the key for other input. |
| `team_name_taken` | 409 | no | Rename the team in aicrew, then register it again. |
| `cursor_ahead` | 409 | no | Reconcile the board by reading its tasks, then read the feed without a cursor. |
| `task_held` | 409 | no | Triage after the hold is released, or after the attempt is withdrawn; never edit a held task. |
| `rate_limited` | 429 | yes | Wait, then request again. |
| `request_in_progress`, `identity_unavailable`, `context_unavailable` | 503 | yes | Retry later with the same key or context; nothing was applied. |

## Bounds

The limits below are values fixed by this contract. An implementation may tighten them. Relaxing any of them requires a reviewed v2.

- An aicrew challenge lives at most 5 min.
- A receipt lives at most 60 s. Each (token, peer, challenge) has at most one live receipt, and each token may request at most 10 receipts per minute.
- Redemption outcomes are kept for 15 min. A same-key wait on the server lasts at most 5 s, and aicrew's redemption call times out after at most 10 s.
- An introspection call gets one attempt of at most 2 s, and its reply body may be at most 16,384 bytes.
- An aimem-scoped handle lives at most 15 min, and after a refresh the old handle overlaps for at most 60 s.

## D1 boundary and delivery

The D1 enrollment path issues the individual credential; its wire is [enrollment.v1](DESIGN-AIFORGE-ENROLLMENT-WIRE.md). This contract only verifies that credential. A freshly enrolled user-scoped token can request a receipt immediately. The proof route never accepts an enrollment subcode, and a peer credential can never call enrollment. When D1 reissues a credential, it revokes the old token in the same transaction. Receipts that are still outstanding for the old token then fail with `credential_inactive`. Sessions bound to the old token get `context_stale` until aicrew re-proves them.

E3 implements proof issuance, redemption and peer registration against a fake aicrew. E4 implements introspection and the team-mode verifier against a fake introspection server. E5 implements local binding. The fixture test in `internal/server/identity_wire_contract_test.go` is a fake consumer. It checks coverage, the parity between the fixtures and the proposed OpenAPI, the bounds, and that no secret appears in a response. It also checks that each contract path is a live route that requires TLS and names no MCP tool, and that the hub never serves the aicrew-owned route. It does not prove authorization; `internal/server/identity_routes_test.go` exercises the served routes.

## E3 implementation boundary

The owner approved splitting E3 and made four implementation decisions (E3 task comments seq169 and seq170).

**Split.** E3a is the internal ledger. E3b adds the routes over TLS that aimem terminates itself. E3c adds the operator CLI. **E3c must be delivered before the real pilot and before onboarding is accepted.** The web console remains deferred.

**TLS deployment requirement (from E3b onward).** The proof, redemption and peer-management routes accept a request only when aimem terminated its TLS itself, meaning the hub is started with a certificate and key. A request over plain HTTP, or one terminated by a proxy, is refused. Forwarded headers are never accepted as proof of TLS. Proxy-terminated TLS is deferred. Routes unrelated to identity keep their current behavior.

**Peer credential lifecycle.**
- **Format.** A peer credential is `aimem_peer_` followed by 256 random bits in hex. It is returned once, when issued, and stored only as a SHA-256 digest.
- **Scope.** It is bound to one registered peer and to the `identity.redeem` operation family. Since task C6b, a peer credential permits exactly one operation. The same peer can also hold `reservation.read` credentials for aicrew's read scope ([coordination contract](DESIGN-AIFORGE-COORDINATION-WIRE.md) §2), which cannot redeem, and, since the first pilot's follow-ups, `team.register` and `team.read` credentials ([Team registration and read](#team-registration-and-read-teamregister-teamread)), `board.read` credentials for the board feed ([Board feed](#board-feed-boardread)), `task.read` credentials for one task's text ([Task text](#task-text-taskread)), and `review.read` credentials for the review records ([Review records](#review-records-reviewread)). Each reaches only the routes of its own operation. Since access schema 13, a credential carries a list of these operations instead of one, so that one credential can serve a peer's every operation. It reaches only the routes of the operations on its list, and a credential of an earlier schema is a list of its one operation. The operator replaces a list with `aimem identity cred operations`; the bearer stays the same.
- **Limits.** It lives at most 366 days. A peer has at most two active credentials for each operation, so a rotation can overlap; since access schema 13, at most two active credentials of a peer list any one operation.
- **Lost issuance response.** The bearer cannot be recovered. The admin lists the peer's credential metadata, revokes the credential that was never received, and issues a new one.
- **Expiry.** An expired credential is refused as if unknown and no longer counts toward the limit of two.
- **Revocation.** It applies to authentication that starts after it commits, affects only that credential, and is idempotent. Disabling a peer refuses all of its credentials.
- **Rotation.** Issue a second credential, move aicrew to it, then revoke the old one. Issuing a third while two are active is refused.
- The bearer is never logged or audited.

**Outbound introspection credential.** Aimem's copy of the credential that aicrew issues was deferred to E4; E4a delivers it (see [E4 implementation boundary](#e4-implementation-boundary)). E3 stores the peer's introspection endpoint and TLS trust binding.

**E3a status.** Access schema 4 adds four ledger tables: `identity_peers`, `identity_peer_credentials`, `identity_receipts` and `identity_redemptions`. The code is `internal/access/identity_proofs.go`. Its only callers are E3b's routes; no MCP tool or command reaches it. Refusal reasons are audited under `identity.redeem.refused.<reason>`, while callers see only the stable codes above. Aimem stores and compares redemption keys only in `k1_` form.

**Schema 4 upgrade and rollback.** The migration from schema 3 is additive and runs in one transaction; all existing data is preserved. Older binaries refuse schema 4, so rolling back the binary alone is not supported. Back up the state root before upgrading. A rollback restores the pre-upgrade `access.db` together with the matching hub state.

**E3b status.** `internal/server/identity.go` serves the two wire routes and six hub-admin routes, all only over TLS terminated by the hub:

| Route | Caller |
| --- | --- |
| `POST /v1/identity/proofs` | A live user-scoped individual token. Host-managed admin, legacy writer, project-scoped and read-only credentials get `credential_scope_forbidden`. |
| `POST /v1/identity/peers/{service_id}/redemptions` | The registered peer's `aimem_peer_` credential, for its own `service_id` only (`peer_forbidden` otherwise). |
| `GET`, `POST /v1/identity/peers`; `PUT /v1/identity/peers/{service_id}` | Hub admin: list, register, disable or re-enable the peer. |
| `POST /v1/identity/peers/{service_id}/retirement` | Hub admin: retire a disabled peer. One transaction removes its credentials, team profiles with their grants, proof receipts and redemptions, then the peer; one audit row lists the counts, and the audit history is kept. The service ID and its team UUIDs can then be registered again; a receipt redeemed under it reads as unknown. An enabled peer is refused (409). |
| `GET`, `POST /v1/identity/peers/{service_id}/credentials`; `DELETE …/credentials/{credential_id}` | Hub admin: list metadata, issue (bearer shown once, `no-store`), revoke. |

A peer credential authenticates as a separate `peer` role that the bearer gate confines to the redemption route shape; every other route, including `/mcp`, refuses it before any handler runs. The peer listing reports `introspection_operational` (always false until E4a computes it). Proof and credential-issue responses are `no-store`, and no refusal, log line or audit record carries a secret. A proof or redemption waits at most 5 s for the store: the bearer gate starts a request deadline of 5 s before it authenticates, the authentication queries and the ledger transaction both run under it, and a call that cannot proceed in time answers the retryable `request_in_progress` without applying anything. The bound covers contention inside the hub process, where every access-store call shares one connection. A SQLite lock held by another process is bounded separately by the store's 5 s busy timeout, because the database driver does not abandon a busy wait early when the deadline passes. Every refusal the gate makes on the two wire routes (a missing, unknown, revoked or expired bearer, or the wrong kind of credential) uses the refusal envelope: `invalid_credential` on the proof route and `peer_unauthenticated` on the redemption route, or `credential_scope_forbidden` for a peer bearer on the proof route. The gate recognizes the two wire routes with the same pattern matching the route mux dispatches with, so a percent-encoded spelling such as `/v1/identity/%70roofs` gets the same envelope, deadline and peer confinement as the literal path.

**Deploying E3b.** The hub must be started with `AIMEM_TLS_CERT` and `AIMEM_TLS_KEY` so that its TCP listener terminates TLS itself. Without them, and on the local unix socket, every identity route answers `tls_required`. Clients, including the E3c operator CLI, connect to that listener with certificate verification enabled and never disable it.

**E3c status (operator CLI).** `aimem identity peer list|register|enable|disable` and `aimem identity cred list|issue|rotate|revoke` (`cmd/aimem/identity.go`) drive the admin routes. They cannot use the local unix socket, so they connect to the hub's TLS listener:
- **Hub trust.** The CLI verifies the hub's certificate against the system roots, `--hub-ca-file`, or an explicit `--hub-pin sha256-<SPKI>`. There is no insecure mode and no fallback. The registered peer endpoint's trust binding (`--peer-trust-dns` or `--peer-trust-pin`) is a separate setting.
- **Admin bearer.** It is read only from `--admin-token-file`, which must be private. On Unix that means a regular file owned by the current user with no group or other access. On Windows the CLI checks the file's DACL: only the current user, SYSTEM and Administrators may be able to read it or change its access.
- **Issued bearer.** It is written only to `--output` (`--secret-file` is its old name, kept for one release): a new file, or `-` for standard output into a pipe, refused when standard output is a terminal. That file is created exclusively and privately (mode 0600, or a protected owner-only DACL) *before* the request, so an existing path or a missing directory means nothing is issued. The bearer never appears in output.
- **Lost responses.** If the hub confirms a credential but its bearer cannot be written, only that credential is revoked, and the result is reported. An unknown outcome never triggers a reissue or a guessed revocation. The CLI lists the unrevoked credentials that did not exist before the request and the safe next step. It finds them by comparing credential IDs against a snapshot taken before the request, and shows expiry as the hub reports it without judging it against the local clock. Every command it tells the operator to run is complete and runnable. It repeats the hub URL, the path of the admin token file (never the token itself) and the trust option. Each argument is quoted literally for the platform's operator shell: POSIX single quotes on Unix, and PowerShell single quotes on Windows. A path containing quotes, `$`, backquotes or spaces is therefore passed through exactly.
- **Rotation.** `rotate` issues the second credential only. Once aicrew uses it, the operator revokes the old one explicitly.

## E4 implementation boundary

The operator approved splitting E4 into E4a and E4b and decided its open points (E4 task comments seq186 and seq187).

**E4a status.** E4a makes introspection work as a client and closes team mode, without serving any team operation:

- **Outbound credential.** The hub reads the bearer aicrew issued for introspection from the file named by `AIMEM_INTROSPECTION_TOKEN_FILE`, on every call, so a replaced file takes effect on the next one. The file must be private: on Unix a regular file owned by the hub's account with no group or other access, and on Windows a file whose DACL lets only that account, SYSTEM and Administrators read it or change its access. Otherwise it is not used. The bearer never enters the database, state backups, the admin API, responses, logs or the audit. Rotation is: replace the file, confirm with `aimem identity peer check`, then have aicrew revoke the old credential.
- **Client.** `internal/introspect` makes one attempt of at most 2 s per call. It follows no redirect, ignores proxy settings, and verifies the peer's TLS identity against the registered binding: system roots plus the registered DNS name for `ca_dns`, or the leaf's SPKI for `spki_sha256`. It sends the version in both places with a fresh nonce, reads at most 16,384 bytes, refuses unknown fields and trailing data, and applies every §3 check except the profile link, which belongs to the E4b verifier. An inactive reply must carry nothing but its nonce.
- **`introspection_operational`.** The peer listing computes it without a network call. It is true only for the single enabled peer on this hub whose endpoint is the https URL of `/v1/crew/introspect`, with a valid trust binding, while the credential file is usable.
- **Operator check.** `aimem identity peer check SERVICE` (`POST /v1/identity/peers/{service_id}/check`, hub admin, hub TLS only) has the hub send one introspection with a random handle that no session holds. Only a verified inactive answer is healthy. The answer and the audit record (`identity_peer.check.<outcome>`) name a fixed outcome and never the credential or the handle.
- **Team-mode gate.** A request carrying `X-Aimem-Team-Context` is in team mode, whatever the header's value. Every such request is refused before any handler runs and before aicrew is contacted. This covers every route on the TCP listener, `/mcp`, the public pages (which then require a bearer) and the local socket. A missing or unknown bearer gets `invalid_credential`. A malformed or repeated header gets `invalid_request`. A credential other than a live, user-scoped individual token, including the operator on the local socket, gets `credential_scope_forbidden`. Otherwise the answer is `team_operation_unsupported`. No team-mode request is ever served as a personal request. Requests without the header behave exactly as before.

**E4b status.** Team mode serves exactly eight routes (`teamRoutes` in `internal/server/teamcontext.go`): `GET /v1/access/identity` as the context report, the five task reads (list, get, history, comment list, comment get) and the two epic reads (list, get). Later increments added the task counts read, `GET /v1/projects/{p}/tasks/counts`, under the same rule as the list, the member reservation routes (C6a), the pilot's knowledge reads (19d8), the project repository read ([Team registration and read](#team-registration-and-read-teamregister-teamread)) and the coordinator's triage writes, `POST /v1/tasks/{id}/triage` and `POST /v1/tasks/{id}/comments`: only a verified coordinator, under the profile's grant, with `role_forbidden` for every other role and `task_held` for a task under a reservation, except a comment by a coordinator of the team that holds the task ([DESIGN-AIFORGE-PILOT-1](DESIGN-AIFORGE-PILOT-1.md) §4). A member's report document, `PUT /v1/projects/{p}/docs/{name}` for `report-` names only, followed ([Team-mode report documents](#team-mode-report-documents)). Every other route keeps `team_operation_unsupported`, sent before aicrew is contacted. On a team route the hub runs §4 in order:

1. It authenticates the individual bearer as usual.
2. It picks the single operational peer; none, or an ambiguous one, is `context_unavailable`.
3. It makes exactly one introspection call per request, bounded by the caller's cancellation and the 2 s budget, and caches nothing.
4. It binds the reply to the caller. A different user, or a reply naming another hub, is `identity_mismatch`. The same user with a different token is `context_stale`, and so are an inactive or expired handle.
5. `(service_id, team_id)` must name an enabled team access profile; otherwise `context_stale`.
6. Every aicrew role may read.

Where a read resolves its project, the hub then evaluates only that profile's live grant on the project's access instance, together with the caller's live user-scoped token. Personal and group grants never count, and a missing grant is `grant_denied`. The context report lists the verified session and the projects the profile currently grants. It says `task_write: false` (since the first pilot's triage, `triage` for the coordinator role) and `knowledge: read` (the pilot's recall and shared-document reads on those projects, task 19d8; `unavailable` before it), and `doc_write: "report-*"` (the documents team mode writes), and it shows no handle and no other member.

Every verified request is audited as `team.verified`. Every team-mode refusal after authentication is audited as `team.refused.<code>`, including the gate's own `invalid_request`, `credential_scope_forbidden` and `team_operation_unsupported`. The actor is the authenticated user, or `credential:<name>` for any other credential. The subject names the session's service, team, session, generation, role and route when the session is known, and otherwise the request line; it always names the reason and the correlation ID, and never the handle. Each of these refusals carries `active_mode: "team"` and that correlation ID. The local socket's refusals are the exception: their caller is the operator, not an authenticated credential, so they are neither audited nor mode-tagged.

**Team profile administration (task 01a0deb1).** The hub admin manages profiles and their grants over the hub's TLS listener only, under the registered peer, with the same admin-only and `tls_required` rules as the peer routes. The `aimem identity team` CLI drives the routes.

| Route | Operation |
| --- | --- |
| `GET`, `POST /v1/identity/peers/{service_id}/teams` | List profiles with their grants, or create one from `{team_id}` |
| `PUT …/teams/{team_id}` | Disable or re-enable a profile with `{disabled}` |
| `GET …/teams/{team_id}/grants` | List a profile's grants |
| `PUT`, `DELETE …/teams/{team_id}/grants/{project}` | Grant or revoke a project |
| `DELETE …/teams/{team_id}/grant-instances/{instance}` | Revoke an orphaned grant by its access instance |

**Rules.**
- **Creating a profile.** Since the first pilot's follow-ups, aicrewd creates and names its profiles itself with `team.register` ([Team registration and read](#team-registration-and-read-teamregister-teamread)); the operator's create below is kept for one release. The service must be a peer registered on this hub, enabled or disabled. The team ID is an identity ID (1–128 of `A-Z a-z 0-9 . _ : -`), because that is the shape an introspection reply carries. It must not be `.` or `..`: such an ID would be a dot path segment, which HTTP routers clean away. The hub and the CLI both refuse it at creation. Aicrew generates its team IDs, so no real team is dot-only. A duplicate `(service, team)` is 409. There is no delete: the link is immutable, and disabling is the off switch.
- **Grants.** A grant is stored against the project's access instance, and a grant by name mints the instance if the project has none yet. Reserved, user and group projects and unknown projects are refused. A revoke by name never mints an instance. Both directions are idempotent.
- **Audit.** Every change is audited under the admin: `team_profile.create`, `team_profile.disabled.<bool>` and `team_grant.<bool>`. Each subject names the service, team, profile and, for grants, the instance. A no-op is audited too.
- **Effect.** The verifier reads profiles and grants live on every team request, so a change applies from the next request whose check starts after it commits. A revoked grant gives `grant_denied`, and a disabled profile gives `context_stale`.

**Team mode requires hub-terminated TLS (task 01a0e121, decision P5).** A team-mode request carries the individual bearer and a session handle, so the gate's first check after authentication refuses one that did not arrive over TLS this hub terminated itself. The refusal is `tls_required`, audited as `team.refused.tls_required`, and it comes before the header, credential and route checks and before any introspection. Forwarded headers (`X-Forwarded-Proto`, `Forwarded`, `X-Forwarded-Ssl`) never count, and neither does a TLS-terminating proxy. The local socket keeps its own refusal. Personal mode is unchanged on every listener. Every team deployment already needs hub TLS, because the proof and redemption routes that link an agent to aicrew refuse anything else.

## Team registration and read (`team.register`, `team.read`)

The first pilot's follow-ups ([DESIGN-AIFORGE-PILOT-1](DESIGN-AIFORGE-PILOT-1.md) §2 and §3) give aicrewd two bounded peer operations. aicrewd owns its teams and their names; the hub owns grants, repositories and process pins. Neither operation can attach a project, re-enable a profile, or reach another peer's teams. A compromised aicrewd peer can therefore rename and read its own teams, and nothing more.

**Shared rules.**
- **Credential.** Each operation needs a peer credential issued for exactly that operation (`aimem identity cred issue --operation team.register|team.read`). It reaches no other route, and no other credential reaches these: another operation's peer credential gets `peer_forbidden`, and any other bearer gets `peer_unauthenticated`. The path's `service_id` must be the credential's own peer, or the answer is `peer_forbidden`.
- **Transport.** The hub accepts only TLS it terminated itself (`tls_required` otherwise) and requires `X-Aimem-Identity-Version: 1` (`unsupported_version` otherwise).
- **Bound.** Both operations share the read scope's bound of 60 calls per minute per credential (`rate_limited`).
- **Audit.** Every outcome is audited under the actor `peer:<service>`, refusals included, as `team.register.<outcome>` or `team.read[.refused.<code>]`.
  - A refusal before the store is reached (`tls_required`, `unsupported_version`, `peer_forbidden`, `rate_limited`, or `invalid_request` for a malformed body) names the credential ID, the team UUID when the path carries one, the request path and the correlation ID the caller received. This includes another operation's credential, which the bearer gate refuses before any handler runs.
  - A bearer that is not a peer credential has no peer to attribute and is not audited.
- **MCP.** Neither operation is exposed as an MCP tool.

**`team.register`: `PUT /v1/identity/peers/{service_id}/team-registrations/{team_id}`** with `{"team_name": "…"}`.
- **Input rules.** The team ID is aicrew's team UUID in lowercase canonical form; the name follows the hub's name rule (1 to 128 UTF-8 bytes, no surrounding whitespace, no control character). Anything else is `invalid_request`.
- **Effect.** It creates the peer's profile for that team, or renames it. Renaming to the current name succeeds and changes nothing. It never creates or touches a grant.
- **Refusals.**
  - A team UUID that another peer holds is `peer_forbidden`.
  - A name another team of the same peer holds is `team_name_taken` (409). Names are unique per peer, and the store enforces this with a partial unique index, so two concurrent registrations cannot both take one name.
  - A profile the operator disabled is `profile_disabled` (403). It stays disabled; only the operator re-enables it.
- **Answer.** `{profile_id, team_id, team_name, created, previous_name}`.
- **Audit.** `team.register.created`, `.renamed`, `.unchanged` or `.refused.<code>`, with the service, team, old and new name and profile. A refused rename of an existing profile, an invalid name included, names that profile and its current name.
- **Grants after a rename.** Grants bind the profile, never the name, so a rename moves no grant. The operator's `aimem identity team grant|revoke` resolve `--team-name` within the peer and print the name and team ID they acted on.

**`team.read`: `GET /v1/identity/peers/{service_id}/team-reads`** (all of the peer's teams, as `{teams: [...]}`) **and `…/team-reads/{team_id}`** (one team).
- **Answer.** For each of the calling peer's own teams: `team_id`, `team_name`, `enabled` and `projects`. Each granted project carries its `repository` (`kind`, `url`, `host` with the port when the URL names one, `access`; or `null`), its `process` pin (or `null`) and its `review_gates` record, always present (task 01a27321): `{status, external_review, external_reviewer}`, `status` `set` or `not_set`. `external_review` is `required` or `none` and `external_reviewer` is the forge login the external review is posted from, present exactly when required; both are `null` when `not_set`, which is never `none`. The record names one login for the project's own repository and binds no host: `required` with a `null` repository reads as host unknown. A stored record no set could store (no command writes one) refuses the whole read with `identity_unavailable`, never a partial or guessed answer: a compound-fault state that fails safe. Beside it stands `scope_owners`, always present (task 01a29e05): `{status, accounts}`, the forge logins whose word on a pull request's scope binds. `accounts` is a list when `set`, empty when the person named none, and `null` when `not_set`, which is never "none named"; its status is its own, whatever `review_gates` says, and a stored list no set could store refuses the whole read in the same way. A key absent from a project means a hub older than the field, which a reader reads as unknown.
- **Disabled profile.** It is answered with `enabled: false` and no projects.
- **Gone project.** A grant whose project no longer exists is left out.
- **Unknown team.** An unknown team ID, or another peer's team, is `not_found` (audited as `team.read.refused.not_found`). A successful read is audited as `team.read`.
- **Never returned.** Tasks, members, knowledge and other peers' teams.
- **Authority of the answer.** The pin `team.read` returns serves aicrew's `show`, `check` and gap announcements. The pin an offer carries stays in the coordination contract, and the hub rechecks it at commit.

**Team-mode repository read.** Team mode also serves `GET /v1/projects/{p}/repository` under the profile's live grant, as for the other team reads. Without a grant the answer is `grant_denied`, and so it is for a reserved or unknown project; `?history=1` is `invalid_request`.

**Unchanged.** Team operations under a disabled profile keep `context_stale`.

## Board feed (`board.read`)

aicrew's control plane wakes its coordinator when a task of a granted project changes state on the board ([aicrew's control-plane design](https://github.com/BlackVS/aicrew/blob/6d75e59/docs/DESIGN-CONTROL-PLANE.md), aicrew PR #112 at 6d75e59, A0 and D13). aicrewd reads those changes with one peer operation, once per tick, for all of its teams together. The feed names tasks and states; it never carries a task's content.

**`board.read`: `GET /v1/identity/peers/{service_id}/board-changes`**, with the optional query parameters `cursor` and `limit`.
- **Credential, transport, bound and audit.** As for `team.read` (the shared rules above): a peer credential issued for exactly `board.read` (`aimem identity cred issue --operation board.read`, and `aimem identity peer provision` writes one into `aimem-board-read.token`), the path's own `service_id`, TLS the hub terminated, `X-Aimem-Identity-Version: 1`, and the read scope's bound of 60 calls per minute per credential. A successful read is audited as `board.read` with the number of changes returned; a refusal as `board.read.refused.<code>`.
- **Scope.** The projects granted to the calling peer's enabled team profiles, each once however many of its teams hold the grant. A disabled profile contributes nothing, and a revoked grant stops that project's changes at once. A grant whose project is gone is left out. Another peer's teams and ungranted projects are never read.
- **Entries.** `{project, task_id, revision, from, to, at, required_capability, size}`: the revision that set the state, the state before it (`""` for the task's creation), the state it set, that revision's time, the task's required capability at that revision (`""` when the task does not narrow its project's own), and its typed size at that revision (`XS`, `S`, `M`, `L` or `XL`, or `null` when not set; the key is always present, project schema 29). An edit that keeps the state is not an entry, including one that changes only the required capability or the size. Titles, objectives, comments and every other task field are never returned.
- **Order and cursor.** Each project numbers its changes in commit order (project schema 24, `task_state_changes`). Projects are read in the order of their instance IDs, each from where the cursor left it, until `limit` entries are collected (default 100, at most 500; anything else is `invalid_request`). The answer is `{changes, cursor, more}`. `more` says that a granted project has changes past the returned cursor.
  - The cursor is opaque. It holds the position reached in each project and the peer it was issued to. The same cursor reads the same page again while nothing new is written, and reading on from the returned cursor never skips or repeats a change. A peer that stores the cursor with what it announced, in one transaction, therefore announces each change once.
  - The position of a project whose grant was revoked is carried forward unchanged, so a grant given back resumes where the peer stopped.
  - With no cursor the feed starts at each project's first change. The migration to project schema 24 fills the feed from the task history, so a reader without a cursor also sees the changes made before the upgrade.
- **Refusals.** A cursor that does not decode, holds a position below 1, or was issued to another peer is `invalid_cursor` (400). A cursor past a project's last change is `cursor_ahead` (409): the hub's state was restored or replaced, and the reader reconciles by reading the board, then starts again without a cursor.
- **MCP.** Not exposed as an MCP tool.

## Task text (`task.read`)

aicrewd freezes a task's text on an attempt when it offers the task to a member (aicrew task 01a157fb-4942). The board feed names the task and its revision; this operation reads that one task's text. It reads nothing else of the board.

**`task.read`: `GET /v1/identity/peers/{service_id}/task-reads/{project}/{task_id}`**.
- **Credential, transport, bound and audit.** As for `board.read`: a peer credential issued for exactly `task.read` (`aimem identity cred issue --operation task.read`, and `aimem identity peer provision` writes one into `aimem-task-read.token`), the path's own `service_id`, TLS the hub terminated, `X-Aimem-Identity-Version: 1`, and the read scope's bound of 60 calls per minute per credential. A successful read is audited as `task.read` with the service, project, task and revision; a refusal as `task.read.refused.<code>`.
- **Scope.** Exactly `board.read`'s: a project granted to one of the calling peer's enabled team profiles. A disabled profile grants nothing, and a revoked grant hides the project's tasks at once.
- **Answer.** `{project, task_id, revision, state, title, objective, acceptance_criteria, non_goals, size}` at the task's current revision. `size` is the task's typed size (`XS`, `S`, `M`, `L` or `XL`), or `null` when not set; the key is always present. It is the only size: one written in a title is never read. Comments, evidence, history, the blocker, the next action, dependencies, reservations and members are never returned. The answer is not cached (`Cache-Control: no-store`).
- **Bound of the answer.** The title is at most 256 bytes and the task's editable content at most 32 KiB of JSON (the store's own write limits), so an answer stays under 40 KiB.
- **Refusals.** A project that is not granted to the peer's enabled teams, a reserved project (the user store, a knowledge group), an unknown project and an unknown task all get the same `task_not_found` (404), so a probe learns nothing about what exists outside the grant. The audit records which one it was (`reason=not_granted`, `reserved_project`, `unknown_project` or `unknown_task`).
- **Access-store schema.** The credential table's operation check gains `task.read` in access schema 9. The migration rebuilds the table and keeps every credential with its operation. It is one-way: a hub on schema 9 does not start under an earlier release.
- **MCP.** Not exposed as an MCP tool.

## Review records (`review.read`)

A review of a pull request is kept on the task it delivers as a typed record (aimem task 01a263fc, for aicrew task 01a2607b-34e1). aimem stores the records and answers who wrote them with which roles; aicrew decides which review counts. A record is appended by a member in a team conversation (every role, for its own verified team) or by a user who holds an architect or reviewer role in the team, from a personal session with a grant on the project (`POST /v1/tasks/{id}/reviews`). Nobody changes or deletes one except the hub administrator, who can redact or edit its body only (`POST /v1/admin/reviews/{rid}/change`).

**The feed: `GET /v1/identity/peers/{service_id}/review-reads/{team_id}?cursor=&limit=1..500`**, and **one task: `GET /v1/identity/peers/{service_id}/review-reads/{team_id}/tasks/{project}/{task_id}`**.
- **Credential, transport, bound and audit.** As for `board.read`: a peer credential issued for exactly `review.read` (`aimem identity cred issue --operation review.read`, and `aimem identity peer provision` writes one into `aimem-review-read.token`), the path's own `service_id`, TLS the hub terminated, `X-Aimem-Identity-Version: 1`, and the read scope's bound of 60 calls per minute per credential. A feed page is audited as `review.read` with the count, a task read as `review.read.task`, and a refusal as `review.read.refused.<code>`. Every read writes one audit row, a feed poll that returns nothing included, as `board.read` and `task.read` do. Nothing prunes the audit table: a poll every 5 seconds adds 17,280 rows a day per team, the same growth `board.read` already causes.
- **Scope.** The projects granted to the path's team, which must be one of the peer's own enabled team profiles. A record written for another team on a task of a project granted to both is in the read too, marked with the team it was written for.
- **Answer.** `{service_id, team_id, reviews, cursor, more}` for the feed and `{service_id, team_id, reviews}` for a task, each record `{id, project, task_id, task_sequence, sequence, writer {user_id, token_id, name}, team {service_id, team_id}, context {mode, role}, at, changed, record {pull_request, attempt_id, subject {kind, value}, verdict, level, owner_risk, body}, writer_roles}`. `writer_roles` are the writer's architect and reviewer roles in the path's team as of the read: assigned, plus taken and unexpired, sorted, and an empty list for none. A task read lists every record of the task in `task_sequence` order.
- **The cursor.** As the board feed's: opaque, a position per project, bound to the peer and the team. It moves with each record's insert; an administrator's change rewrites the record in place and does not appear in the feed again, while a task read shows its current `changed` mark.
- **Refusals.** Another service's team, an unknown team and a disabled profile are `not_found` (404). A project not granted to the team, an unknown project and an unknown task on the task read are `task_not_found` (404). Another operation's credential is `peer_forbidden` (403). Cursor refusals are the board feed's.
- **Access-store schema.** The credential table's operation check gains `review.read` in access schema 12. The migration rebuilds the table and keeps every credential with its operation. It is one-way.
- **MCP.** Not exposed as an MCP tool. A member's own tools are `add_task_review` and `list_task_reviews`.

## Team-mode report documents

aicrew's control plane lets a team member deliver a report as a hub document ([aicrew's control-plane design](https://github.com/BlackVS/aicrew/blob/6d75e59/docs/DESIGN-CONTROL-PLANE.md), aicrew PR #112 at 6d75e59, A0c and 8.4). Before this, team mode wrote no document, and a report lived only in the member's submit text.

**`PUT /v1/projects/{p}/docs/{name}` in team mode**, with the body `{body, base_rev, updated_by}` of the personal write.
- **Who.** Every member role (coordinator, worker, independent), under the gate's usual checks: hub-terminated TLS, a verified context, and the caller's live user-scoped token.
- **Which documents.** Only a name that starts with `report-`. Any other name is `invalid_request` (400, audited with `reason=report_name`). The prefix keeps a member from rewriting the project's other documents, which other sessions read as context.
- **Which projects.** Only one the team profile holds a live grant on. An ungranted, unknown or reserved project is `grant_denied` (403), and nothing is written.
- **Revisions.** Compare-and-swap, as in personal mode. `base_rev` 0 creates the document. A stale `base_rev` is answered 409 with the current revision, and an identical body is a no-op.
- **Attribution.** The revision's `updated_by` is `<token name>/team:<team id>/<role>`, then the client's label when it sends one. A successful write is audited under the member as `team.doc.write`, with the verified context, project, document and revision.
- **Unchanged.** Deleting, merging and the document log stay `team_operation_unsupported`. An ordinary token in personal mode still writes no document.
- **Context report.** It says `doc_write: "report-*"`.
- **MCP.** A team conversation lists `write_report` (`name`, `body`, `base_rev`, `project`). It refuses a name without `report-` before any hub call, verifies the context, and calls this route with the pinned handle.
