#!/usr/bin/env bash
# CI: a hub's upgrade from the previous release to the tree under test.
#
# In the pinned Debian container the hub installer's container check uses,
# as root and without systemd (AIMEM_NO_SERVICE=1):
#   1. the previous release's own hub installer, fetched from its tag as the
#      published one-liner does, installs that release's published binary;
#   2. that hub writes data: a project with tasks on, a task with a
#      comment, a memory, and a team with a member;
#   3. the tree's install-hub.sh upgrades it from an export of the tree,
#      built as the release it stands for;
#   4. the tree's hub reads back what the previous release wrote. The
#      installer's state copy is the previous state at the previous schema,
#      and each project's journal is at the tree's schema: a real migration
#      when the tree's schema is newer, said so when it is the same.
#
# The versions come from scripts/upgrade-versions.sh (full history needed).
# A manual run may name the release to start from (AIMEM_UPGRADE_FROM) to
# run the migration branch now; that is no supported skip-release path.
# The systemd part of an upgrade stays with check-install-hub-container.sh.
#
# It needs docker, go and git, and touches nothing outside the container
# and a temporary directory.
set -euo pipefail
cd "$(dirname "$0")/.."
export LC_ALL=C
fail() { echo "FAIL: $*" >&2; exit 1; }

# debian:stable-slim, pinned by digest, as check-install-hub-container.sh.
IMAGE=${IMAGE:-debian@sha256:9e3624ad785d0d322f0c69194c2c0ebba7bc5fda3e2c6523ac095b4f08a12ba7}
eval "$(bash scripts/upgrade-versions.sh | grep -E '^(FROM|TO)=v[0-9]+\.[0-9]+\.[0-9]+$')"
[ -n "${FROM:-}" ] && [ -n "${TO:-}" ] || fail "scripts/upgrade-versions.sh printed no FROM and TO"
schema_of() { # source of internal/store/store.go: its currentSchema
  sed -n 's/^const currentSchema = \([0-9][0-9]*\)$/\1/p'
}
from_schema=$(git show "$FROM:internal/store/store.go" | schema_of)
to_schema=$(schema_of < internal/store/store.go)
[ -n "$from_schema" ] && [ -n "$to_schema" ] || fail "cannot read the schema version of $FROM or of the tree"
[ "$to_schema" -ge "$from_schema" ] || fail "the tree's schema $to_schema is older than $FROM's $from_schema"
access_schema_of() { # source of internal/access/store.go: its accessSchema
  sed -n 's/^const accessSchema = \([0-9][0-9]*\)$/\1/p'
}
from_access=$(git show "$FROM:internal/access/store.go" | access_schema_of)
to_access=$(access_schema_of < internal/access/store.go)
[ -n "$from_access" ] && [ -n "$to_access" ] || fail "cannot read the access schema version of $FROM or of the tree"
[ "$to_access" -ge "$from_access" ] || fail "the tree's access schema $to_access is older than $FROM's $from_access"
msg_schema_of() { # source of internal/msgstore/store.go: its schemaVersion
  sed -n 's/^const schemaVersion = \([0-9][0-9]*\)$/\1/p'
}
from_msg=$(git show "$FROM:internal/msgstore/store.go" | msg_schema_of)
to_msg=$(msg_schema_of < internal/msgstore/store.go)
[ -n "$from_msg" ] && [ -n "$to_msg" ] || fail "cannot read the messages schema version of $FROM or of the tree"
[ "$to_msg" -ge "$from_msg" ] || fail "the tree's messages schema $to_msg is older than $FROM's $from_msg"
echo "hub upgrade: $FROM (the previous release, schema $from_schema, access schema $from_access, messages schema $from_msg) -> $TO (this tree, $(git rev-parse --short HEAD), schema $to_schema, access schema $to_access, messages schema $to_msg)"

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
x=$tmp/export/aimem/$TO
mkdir -p "$x"
CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags "-s -w -X main.version=$TO" -o "$x/aimem-linux-amd64" ./cmd/aimem
printf '%s  aimem-linux-amd64\n' "$(sha256sum < "$x/aimem-linux-amd64" | cut -d' ' -f1)" > "$x/SHA256SUMS"
printf 'aiforge-export 1\naimem %s\n' "$TO" > "$tmp/export/MANIFEST"
cp install-hub.sh "$tmp/install-hub.sh"

cat > "$tmp/run.sh" <<'EOS'
#!/usr/bin/env bash
set -euo pipefail
fail() { echo "FAIL: $*" >&2; exit 1; }
export DEBIAN_FRONTEND=noninteractive LC_ALL=C
apt-get -qq update >/dev/null && apt-get -qq install -y --no-install-recommends curl ca-certificates jq sqlite3 >/dev/null

# Any systemctl or loginctl call is recorded, and fails.
for t in systemctl loginctl; do
  printf '#!/bin/sh\necho "$0 $*" >> /tmp/systemd-calls\nexit 1\n' > "/usr/local/bin/$t"
  chmod 755 "/usr/local/bin/$t"
done

H=/home/sessiond
BIN=$H/.local/bin/aimem
ENVF=$H/.config/aimem/env
STATE=$H/.local/state/aimem
P=upgrade-scenario
URL=http://127.0.0.1:8440
dl=https://github.com/BlackVS/aimem/releases/download/$FROM

# The CLI as the service user, in the environment the serve line gives it.
cli() { runuser -u sessiond -- env -u XDG_RUNTIME_DIR HOME=$H "$BIN" "$@"; }
# api METHOD PATH [BODY]: the hub's HTTP API with the env file's admin token,
# which is read from the file and never printed. Fails on a non-2xx answer.
api() {
  local auth body=()
  auth="Authorization: Bearer $(sed -n 's/^AIMEM_HTTP_TOKEN=//p' "$ENVF")"
  [ $# -lt 3 ] || body=(-H 'Content-Type: application/json' -H "Idempotency-Key: upgrade-$RANDOM-$RANDOM" --data "$3")
  curl -sS --fail-with-body -m 20 -X "$1" -H @<(echo "$auth") "${body[@]}" "$URL$2"
}
health() {
  curl -s -m 2 -o /dev/null -w '%{http_code}' -H @<(echo "Authorization: Bearer $(sed -n 's/^AIMEM_HTTP_TOKEN=//p' "$ENVF")") "$URL/v1/health" || true
}
serve() { # log: start the hub with the installer's last line
  local cmd
  cmd=$(tail -n 1 "$1")
  case "$cmd" in "runuser -u sessiond -- "*" serve'") ;; *) fail "the last line is not the serve command: $cmd" ;; esac
  eval "$cmd" > /tmp/serve.log 2>&1 &
  for _ in $(seq 1 60); do [ "$(health)" = 200 ] && return 0; sleep 0.5; done
  cat /tmp/serve.log; fail "the printed command did not start a hub that answers /v1/health"
}
# stop_hub: stop the serve and wait until its process is gone, not only
# until /health stops answering: a serve still closing its journals holds
# their lock, and the next read of the state then finds it locked. A
# zombie counts as gone (it holds no files).
stop_hub() {
  local p pids= alive=
  for p in /proc/[0-9]*; do
    tr '\0' ' ' < "$p/cmdline" 2>/dev/null | grep -q "^$BIN serve" || continue
    pids="$pids ${p#/proc/}"
    kill "${p#/proc/}" 2>/dev/null || true
  done
  [ -n "$pids" ] || fail "no serve process to stop"
  for _ in $(seq 1 40); do
    alive=
    for p in $pids; do
      [ -e "/proc/$p" ] && ! grep -q '^State:[[:space:]]*Z' "/proc/$p/status" 2>/dev/null && alive="$alive $p"
    done
    [ -n "$alive" ] || return 0
    sleep 0.5
  done
  fail "the hub's serve process did not exit within 20 s (pid$alive)"
}
version() { cli version | awk '{print $2}'; }
user_id() { api GET /v1/access | jq -r --arg n "$1" '.users[] | select(.name == $n) | .id'; }
# enrolled TEAM USER: the team record enrolls USER, not as its coordinator.
enrolled() {
  api GET "/v1/projects/$P/teams/$1" | jq -e --arg u "$2" '[.enrollment[] | select(.user_id == $u and .coordinator == false)] | length == 1' > /dev/null
}
# schemas ROOT: "<project id> <schema>" for each project journal under ROOT.
schemas() {
  local db
  for db in "$1"/projects/*/journal.db; do
    [ -e "$db" ] || continue
    echo "$(basename "$(dirname "$db")") $(sqlite3 -readonly "$db" "SELECT value FROM meta WHERE key='schema_version'")"
  done
}
# access_schema ROOT: the access store's schema under ROOT.
access_schema() { sqlite3 -readonly "$1/access.db" "PRAGMA user_version"; }
# msg_schema ROOT: the hub's own messages store's schema under ROOT.
msg_schema() { sqlite3 -readonly "$1/messages/messages.db" "PRAGMA user_version"; }
# has ROOT TABLE ID: the row ID is in TABLE of some project journal under ROOT.
has() {
  local db
  for db in "$1"/projects/*/journal.db; do
    [ "$(sqlite3 -readonly "$db" "SELECT count(*) FROM $2 WHERE id='$3'")" = 1 ] && return 0
  done
  return 1
}

echo "--- $FROM's own hub installer, from its tag"
curl -fsSL "https://raw.githubusercontent.com/BlackVS/aimem/$FROM/install-hub.sh" -o /tmp/from-install-hub.sh
AIMEM_NO_SERVICE=1 bash /tmp/from-install-hub.sh > /tmp/install.log 2>&1 || { cat /tmp/install.log; fail "$FROM's installer failed"; }
cat /tmp/install.log
[ ! -e /tmp/systemd-calls ] || fail "systemd was called: $(cat /tmp/systemd-calls)"
[ "$(version)" = "$FROM" ] || fail "installed $(version), want $FROM"
curl -fsSL -o /tmp/SHA256SUMS "$dl/SHA256SUMS"
[ "$(sha256sum < "$BIN" | cut -d' ' -f1)" = "$(awk '$2 == "aimem-linux-amd64" { print $1 }' /tmp/SHA256SUMS)" ] ||
  fail "the installed binary is not $FROM's published aimem-linux-amd64"
cp "$BIN" /tmp/from-aimem # kept for the one-way step: the upgrade replaces $BIN
serve /tmp/install.log
echo "ok: $FROM's published hub answers"

echo "--- $FROM writes: a project, a task with a comment, a memory, a team with a member"
cli tasks on -p "$P" > /dev/null
task=$(api POST "/v1/projects/$P/tasks" '{"title":"Written by the previous release","objective":"Read back after the upgrade.","acceptance_criteria":"Survives the upgrade.","non_goals":"","state":"BACKLOG","blocker":"","dependencies":[],"candidate_refs":[],"evidence_refs":[],"next_action":"","archived":false}' | jq -r '.id // .task.id')
[ -n "$task" ] && [ "$task" != null ] || fail "$FROM did not return the new task's id"
comment=$(api POST "/v1/tasks/$task/comments" '{"body":"A comment the previous release wrote."}' | jq -r '.id // .comment.id')
[ -n "$comment" ] && [ "$comment" != null ] || fail "$FROM did not return the new comment's id"
memory=$(api POST "/v1/projects/$P/memories" '{"text":"The hub upgrade scenario wrote this memory with the previous release.","kind":"fact"}' | jq -r '.id')
[ -n "$memory" ] && [ "$memory" != null ] || fail "$FROM did not return the new memory's id"
expiry=$(date -u -d '+30 days' +%Y-%m-%dT%H:%M:%SZ)
cli teams provision create "$P" --team Pilot --coordinator upgrade-coordinator --create-user \
  --label upgrade-coordinator --expiry "$expiry" --output /tmp/coordinator.token > /dev/null
cli teams provision add "$P" --team Pilot --member upgrade-worker --role worker --create-user \
  --label upgrade-worker --expiry "$expiry" --output /tmp/worker.token > /dev/null
worker=$(user_id upgrade-worker)
[ -n "$worker" ] || fail "$FROM's access list has no user upgrade-worker"
team=$(api GET "/v1/projects/$P/teams" | jq -r '.teams[] | select(.name == "Pilot") | .id')
[ -n "$team" ] || fail "$FROM lists no team Pilot"
enrolled "$team" "$worker" || fail "$FROM's team Pilot does not enroll upgrade-worker as a worker"
echo "ok: task $task, comment $comment, memory $memory, team Pilot ($team) with upgrade-worker ($worker)"
# A name in the hub's own local registry (its socket's messages store).
cli names register upgrade-name --client codex --role "written by the previous release" > /dev/null
cli names list | grep -q '^local:upgrade-name' || fail "$FROM does not list the local name upgrade-name"
echo "ok: the local name upgrade-name in the hub's messages store"


echo "--- the tree's installer upgrades $FROM to $TO"
stop_hub
[ "$(access_schema "$STATE")" = "$FROM_ACCESS" ] || fail "the access store is at schema $(access_schema "$STATE") under $FROM, want $FROM_ACCESS"
[ "$(msg_schema "$STATE")" = "$FROM_MSG" ] || fail "the messages store is at schema $(msg_schema "$STATE") under $FROM, want $FROM_MSG"
[ ! -e "$STATE/messages/hub.db" ] || fail "$FROM left a messages/hub.db"
if [ "$FROM_ACCESS" -lt 13 ] && [ "$TO_ACCESS" -ge 13 ]; then
  # Peer credentials of every kind at access schema 12: active, two active
  # for one operation, revoked, expired, and a disabled peer's. The peer
  # admin routes need TLS this hub terminates and the hub here serves plain
  # HTTP, so the rows are written into $FROM's own table as its cred issue
  # writes them: a digest of the bearer, the times and the one operation.
  hub_id=$(sqlite3 -readonly "$STATE/access.db" "SELECT id FROM hub_identity")
  [ -n "$hub_id" ] || fail "$FROM's access store has no hub identity"
  now=$(date +%s)
  dig() { printf '%s' "aimem_peer_upgrade_$1" | sha256sum | cut -d' ' -f1; }
  sqlite3 "$STATE/access.db" "
INSERT INTO identity_peers(service_id,hub_id,operation,endpoint,tls_mode,tls_value,disabled) VALUES
 ('upgrade-peer-old','$hub_id','identity.redeem','https://aicrew.example.test/v1/crew/introspect','ca_dns','aicrew.example.test',1),
 ('upgrade-peer','$hub_id','identity.redeem','https://aicrew.example.test/v1/crew/introspect','ca_dns','aicrew.example.test',0);
INSERT INTO identity_peer_credentials(id,service_id,digest,created_at,expires_at,revoked,operation) VALUES
 ('cred-1-active-redeem','upgrade-peer','$(dig 1)',$now,$((now + 86400)),0,'identity.redeem'),
 ('cred-2-active-team-read','upgrade-peer','$(dig 2)',$now,$((now + 86400)),0,'team.read'),
 ('cred-3-second-team-read','upgrade-peer','$(dig 3)',$now,$((now + 86400)),0,'team.read'),
 ('cred-4-revoked-board-read','upgrade-peer','$(dig 4)',$now,$((now + 86400)),1,'board.read'),
 ('cred-5-expired-task-read','upgrade-peer','$(dig 5)',$((now - 86400)),$((now - 60)),0,'task.read'),
 ('cred-6-disabled-peers','upgrade-peer-old','$(dig 6)',$now,$((now + 86400)),0,'review.read');" || fail "cannot write $FROM's peer credentials"
  creds_before=$(sqlite3 -readonly "$STATE/access.db" "SELECT id,service_id,digest,created_at,expires_at,revoked,operation FROM identity_peer_credentials ORDER BY id")
  [ "$(echo "$creds_before" | grep -c .)" = 6 ] || fail "$FROM holds $(echo "$creds_before" | grep -c .) peer credentials, want 6"
fi
before=$(schemas "$STATE")
[ -n "$before" ] || fail "$FROM wrote no project journal under $STATE"
echo "$before" | while read -r id v; do [ "$v" = "$FROM_SCHEMA" ] || fail "project $id is at schema $v under $FROM, want $FROM_SCHEMA"; done
AIMEM_NO_SERVICE=1 AIMEM_BASE=/rel/export bash /rel/install-hub.sh > /tmp/upgrade.log 2>&1 || { cat /tmp/upgrade.log; fail "the upgrade failed"; }
cat /tmp/upgrade.log
[ ! -e /tmp/systemd-calls ] || fail "systemd was called: $(cat /tmp/systemd-calls)"
grep -q "upgraded aimem $FROM -> $TO" /tmp/upgrade.log || fail "no upgrade line"
[ "$(version)" = "$TO" ] || fail "installed $(version), want $TO"
[ "$(sha256sum < "$BIN" | cut -d' ' -f1)" = "$(cut -d' ' -f1 /rel/export/aimem/$TO/SHA256SUMS)" ] || fail "the installed binary is not the tree's build"
serve /tmp/upgrade.log
echo "ok: the hub answers at $TO"

echo "--- $TO reads what $FROM wrote"
[ "$(api GET "/v1/tasks/$task" | jq -r '(.task // .).title')" = "Written by the previous release" ] || fail "$TO does not read $FROM's task $task"
api GET "/v1/tasks/$task/comments" | jq -e --arg c "$comment" '[(.comments // .)[] | select(.id == $c and .body == "A comment the previous release wrote.")] | length == 1' > /dev/null ||
  fail "$TO does not read $FROM's comment $comment"
api GET "/v1/projects/$P/memories" | jq -e --arg m "$memory" '[.memories[] | select(.id == $m)] | length == 1' > /dev/null ||
  fail "$TO does not read $FROM's memory $memory"
[ "$(user_id upgrade-worker)" = "$worker" ] || fail "$TO does not read $FROM's user upgrade-worker ($worker)"
enrolled "$team" "$worker" || fail "$TO does not read team Pilot ($team) with upgrade-worker enrolled"
echo "ok: the task, its comment, the memory and team Pilot with upgrade-worker read back"
if [ "$TO_ACCESS" -ge 11 ]; then
  # Team roles (access schema 11): no user is marked and none holds a role
  # after the upgrade, and the role routes answer on the upgraded store.
  [ "$(sqlite3 -readonly "$STATE/access.db" "SELECT count(*) FROM users WHERE may_take_roles <> 0")" = 0 ] || fail "a user is marked to take roles after the upgrade"
  [ "$(sqlite3 -readonly "$STATE/access.db" "SELECT (SELECT count(*) FROM team_roles) + (SELECT count(*) FROM team_role_takings)")" = 0 ] || fail "a role is held after the upgrade"
  worker_roles() { curl -sS --fail-with-body -m 20 -H @<(echo "Authorization: Bearer $(cat /tmp/worker.token)") "$URL/v1/access/roles"; }
  worker_roles | jq -e '.may_take_roles == false and (.roles | length) == 0' > /dev/null || fail "$TO's role read for upgrade-worker: $(worker_roles)"
  api PUT "/v1/access/users/$worker/role-taking" '{"allowed":true}' > /dev/null
  [ "$(sqlite3 -readonly "$STATE/access.db" "SELECT may_take_roles FROM users WHERE id='$worker'")" = 1 ] || fail "$TO did not mark upgrade-worker"
  # The provisioned token is a team member's, not user-scoped: it takes no role.
  worker_roles | jq -e '.may_take_roles == false' > /dev/null || fail "a token that is not user-scoped may take roles: $(worker_roles)"
  echo "ok: no role held after the upgrade; upgrade-worker is marked on $TO, and its team token still takes no role"
fi
if [ "$TO_ACCESS" -ge 12 ] && [ "$TO_SCHEMA" -ge 28 ]; then
  # Review records (project schema 28, access schema 12): every project has
  # the empty records table, the task's records read answers an empty list,
  # and the peer credential table allows review.read.
  for db in "$STATE"/projects/*/journal.db; do
    [ "$(sqlite3 -readonly "$db" "SELECT count(*) FROM task_reviews")" = 0 ] || fail "$db holds review records after the upgrade"
  done
  api GET "/v1/tasks/$task/reviews" | jq -e '.reviews == []' > /dev/null || fail "$TO's review read of task $task: $(api GET "/v1/tasks/$task/reviews")"
  # The CHECK on the operation names is on the credential table at access
  # schema 12 and on its list table from 13.
  sqlite3 -readonly "$STATE/access.db" "SELECT sql FROM sqlite_master WHERE name IN ('identity_peer_credentials','identity_peer_credential_operations')" | grep -q "'review.read'" ||
    fail "the peer credential table does not allow review.read after the upgrade"
  echo "ok: no review record after the upgrade, the task's records read answers, and review.read credentials are allowed"
fi
if [ "$TO_SCHEMA" -ge 29 ]; then
  # Typed task sizes (project schema 29): every journal has the column, no
  # task has a size, the documented command sets one, an update that does
  # not name it (what an older client sends) keeps it, and an update that
  # names it is refused.
  for db in "$STATE"/projects/*/journal.db; do
    [ "$(sqlite3 -readonly "$db" "SELECT count(*) FROM pragma_table_info('tasks') WHERE name='size'")" = 1 ] || fail "$db has no size column after the upgrade"
    [ "$(sqlite3 -readonly "$db" "SELECT count(*) FROM tasks WHERE size <> ''")" = 0 ] || fail "$db has a task with a size after the upgrade"
  done
  api GET "/v1/tasks/$task" | jq -e '(.task // .) | has("size") | not' > /dev/null || fail "$FROM's task has a size after the upgrade"
  rev=$(api GET "/v1/tasks/$task" | jq -r '(.task // .).revision')
  api POST "/v1/tasks/$task/triage" "{\"expected_revision\":$rev,\"size\":\"M\"}" | jq -e '(.task // .).size == "M"' > /dev/null || fail "triage did not set the size"
  [ "$(api GET "/v1/tasks/$task" | jq -r '(.task // .).size')" = M ] || fail "the size did not land"
  rev=$((rev + 1))
  api PUT "/v1/tasks/$task" "{\"expected_revision\":$rev,\"title\":\"Written by the previous release\",\"objective\":\"Read back after the upgrade.\",\"state\":\"BACKLOG\"}" | jq -e '(.task // .).size == "M"' > /dev/null ||
    fail "an update that does not name the size dropped it"
  rev=$((rev + 1))
  if api PUT "/v1/tasks/$task" "{\"expected_revision\":$rev,\"title\":\"x\",\"state\":\"BACKLOG\",\"size\":\"XS\"}" > /tmp/upd.out 2>&1; then fail "an update carried a size: $(cat /tmp/upd.out)"; fi
  grep -q 'unknown field' /tmp/upd.out || fail "the update with a size: $(cat /tmp/upd.out)"
  api GET "/v1/tasks/$task/history" | jq -e '[(.changes // .)[] | select(.task.size == "M")] | length >= 1' > /dev/null || fail "the history does not hold the size"
  echo "ok: schema 29 on every journal, no size from the upgrade, triage set M, an update kept it, an update carrying a size was refused"
fi
if [ "$FROM_ACCESS" -lt 13 ] && [ "$TO_ACCESS" -ge 13 ]; then
  # Access schema 13: each credential keeps its id, peer, digest, times and
  # state and becomes a list of its one operation; the column is gone.
  creds_after=$(sqlite3 -readonly "$STATE/access.db" "SELECT c.id,c.service_id,c.digest,c.created_at,c.expires_at,c.revoked,group_concat(o.operation)
FROM identity_peer_credentials c JOIN identity_peer_credential_operations o ON o.credential_id=c.id GROUP BY c.id ORDER BY c.id")
  [ "$creds_after" = "$creds_before" ] || fail "the peer credentials changed in the upgrade: $creds_after (want $creds_before)"
  [ "$(sqlite3 -readonly "$STATE/access.db" "SELECT count(*) FROM identity_peer_credential_operations")" = 6 ] || fail "a credential has more than its one operation after the upgrade"
  [ "$(sqlite3 -readonly "$STATE/access.db" "SELECT count(*) FROM pragma_table_info('identity_peer_credentials') WHERE name='operation'")" = 0 ] ||
    fail "the credential table still has its operation column"
  echo "ok: six peer credentials (active, a second active for one operation, revoked, expired, a disabled peer's) kept their id, digest, times and state, each a list of its one operation"
fi
# The hub's registry of hub names: no hub.db after the upgrade; its routes
# answer over TLS only, so this plain listener refuses them with
# tls_required and creates nothing. The local name reads back, and the
# hub's own messages store is at the tree's schema with its rows.
[ ! -e "$STATE/messages/hub.db" ] || fail "the upgrade created messages/hub.db"
plain_names=$(curl -sS -m 20 -o /tmp/hub-names.out -w '%{http_code}' -H @<(echo "Authorization: Bearer $(sed -n 's/^AIMEM_HTTP_TOKEN=//p' "$ENVF")") "$URL/v1/hub/names") || plain_names=none
if [ "$TO_MSG" -ge 9 ]; then
  [ "$plain_names" = 403 ] && grep -q '"tls_required"' /tmp/hub-names.out || fail "$TO answered the hub names over plain HTTP with $plain_names: $(head -c 300 /tmp/hub-names.out)"
fi
[ ! -e "$STATE/messages/hub.db" ] || fail "a refused hub names request created messages/hub.db"
cli names list | grep -q '^local:upgrade-name' || fail "$TO does not list $FROM's local name upgrade-name"
[ "$(msg_schema "$STATE")" = "$TO_MSG" ] || fail "the messages store is at schema $(msg_schema "$STATE") after the upgrade, want $TO_MSG"
if [ "$TO_MSG" -ge 9 ]; then
  sqlite3 -readonly "$STATE/messages/messages.db" "SELECT sql FROM sqlite_master WHERE name='names'" | grep -q "registry IN ('local','hub')" || fail "the names table does not admit a hub row after the upgrade"
  [ "$(sqlite3 -readonly "$STATE/messages/messages.db" "SELECT registry||' '||(SELECT count(*) FROM claims WHERE claims.name=names.name) FROM names WHERE name='upgrade-name'")" = "local 1" ] ||
    fail "upgrade-name lost its registry or its claim row in the upgrade"
  [ "$(sqlite3 -readonly "$STATE/messages/messages.db" "PRAGMA foreign_key_check" | grep -c .)" = 0 ] || fail "the messages store breaks a reference after the upgrade"
fi
if [ "$TO_MSG" -ge 10 ]; then
  # Step 10: a claim's handle digest and its kept fetch, empty on the local
  # store; the local name keeps its claim row.
  [ "$(sqlite3 -readonly "$STATE/messages/messages.db" "SELECT count(*) FROM pragma_table_info('claims') WHERE name IN ('handle_digest','fetch_key','fetch_generation','fetch_point','fetch_items')")" = 5 ] ||
    fail "the claims table lacks step 10's columns after the upgrade"
  [ "$(sqlite3 -readonly "$STATE/messages/messages.db" "SELECT handle_digest||'|'||fetch_key||'|'||fetch_items FROM claims WHERE name='upgrade-name'")" = "||" ] ||
    fail "the local claim of upgrade-name holds a handle or a kept fetch after the upgrade"
fi
echo "ok: no hub.db, the hub names answer $plain_names over plain HTTP, and upgrade-name reads back from messages schema $TO_MSG"
after_memory=$(api POST "/v1/projects/$P/memories" '{"text":"Written by the tree after the upgrade.","kind":"fact"}' | jq -r '.id')

echo "--- the state copy and the schema"
stop_hub
copies=$(ls -d "$STATE".backup-* 2>/dev/null || true)
[ "$(echo "$copies" | grep -c .)" = 1 ] || fail "want one state copy $STATE.backup-*, found: ${copies:-none}"
[ "$(schemas "$copies")" = "$before" ] || fail "the state copy is not $FROM's state: $(schemas "$copies") (want $before)"
has "$copies" tasks "$task" || fail "the state copy does not hold $FROM's task"
has "$copies" memories "$memory" || fail "the state copy does not hold $FROM's memory"
! has "$copies" memories "$after_memory" || fail "the state copy holds a memory written after the upgrade"
[ "$(access_schema "$copies")" = "$FROM_ACCESS" ] || fail "the state copy's access store is at schema $(access_schema "$copies"), want $FROM_ACCESS"
[ "$(msg_schema "$copies")" = "$FROM_MSG" ] || fail "the state copy's messages store is at schema $(msg_schema "$copies"), want $FROM_MSG"
echo "ok: $copies is $FROM's state, at schema $FROM_SCHEMA and access schema $FROM_ACCESS"
[ "$(access_schema "$STATE")" = "$TO_ACCESS" ] || fail "the access store is at schema $(access_schema "$STATE") after the upgrade, want $TO_ACCESS"
schemas "$STATE" | while read -r id v; do [ "$v" = "$TO_SCHEMA" ] || fail "project $id is at schema $v after the upgrade, want $TO_SCHEMA"; done
if [ "$TO_SCHEMA" -gt "$FROM_SCHEMA" ]; then
  echo "migration: schema $FROM_SCHEMA -> $TO_SCHEMA, and $TO read what $FROM wrote"
else
  echo "no schema step: $FROM and the tree are both at schema $TO_SCHEMA"
fi
if [ "$TO_ACCESS" -gt "$FROM_ACCESS" ]; then
  echo "access migration: schema $FROM_ACCESS -> $TO_ACCESS"
fi
if [ "$TO_SCHEMA" -gt "$FROM_SCHEMA" ]; then
  # One way: $FROM's own binary (the one verified above) does not open a
  # project store at the tree's schema. It starts and answers health, skips
  # each such store as newer than itself, answers the task with a storage
  # failure, and leaves every store's schema version as it was.
  before_refusal=$(schemas "$STATE")
  serve_line=$(tail -n 1 /tmp/upgrade.log | sed "s#$BIN serve#/tmp/from-aimem serve#")
  case "$serve_line" in *"/tmp/from-aimem serve"*) ;; *) fail "cannot point the serve line at $FROM's binary: $serve_line" ;; esac
  eval "$serve_line" > /tmp/from-serve.log 2>&1 &
  from_healthy=
  for _ in $(seq 1 60); do [ "$(health)" = 200 ] && { from_healthy=1; break; }; sleep 0.5; done
  [ -n "$from_healthy" ] || { cat /tmp/from-serve.log; fail "$FROM's binary did not become healthy on the upgraded state"; }
  grep -q "database schema v$TO_SCHEMA is newer than this binary (v$FROM_SCHEMA)" /tmp/from-serve.log || { cat /tmp/from-serve.log; fail "$FROM's binary did not say the store is newer"; }
  from_status=$(curl -sS -m 20 -o /tmp/from-task.out -w '%{http_code}' -H @<(echo "Authorization: Bearer $(sed -n 's/^AIMEM_HTTP_TOKEN=//p' "$ENVF")") "$URL/v1/tasks/$task") || from_status=none
  [ "$from_status" = 500 ] && grep -q '"task storage failure"' /tmp/from-task.out ||
    fail "$FROM's binary answered the task with $from_status, want 500 and the storage failure: $(head -c 300 /tmp/from-task.out)"
  for p in /proc/[0-9]*; do tr '\0' ' ' < "$p/cmdline" 2>/dev/null | grep -q '^/tmp/from-aimem serve' && kill "${p#/proc/}" 2>/dev/null || true; done
  sleep 2
  [ "$(schemas "$STATE")" = "$before_refusal" ] || fail "$FROM's binary changed a project store's schema version"
  echo "ok: $FROM's binary answers health, does not open the schema $TO_SCHEMA store ($(grep -o -m1 'database schema v[0-9]* is newer than this binary (v[0-9]*)' /tmp/from-serve.log)), answers the task with 500 $(tr -d '\n' < /tmp/from-task.out), and left every project store's schema version as it was"
fi
if [ "$TO_ACCESS" -gt "$FROM_ACCESS" ]; then
  # One way: $FROM's own binary does not open the access store at the
  # tree's access schema, and leaves its version as it was.
  access_before=$(access_schema "$STATE")
  serve_line=$(tail -n 1 /tmp/upgrade.log | sed "s#$BIN serve#/tmp/from-aimem serve#")
  case "$serve_line" in *"/tmp/from-aimem serve"*) ;; *) fail "cannot point the serve line at $FROM's binary: $serve_line" ;; esac
  eval "$serve_line" > /tmp/from-access-serve.log 2>&1 &
  from_health=none
  for _ in $(seq 1 40); do from_health=$(health); [ "$from_health" = 200 ] && break; sleep 0.5; done
  from_access=$(curl -sS -m 20 -o /tmp/from-access.out -w '%{http_code}' -H @<(echo "Authorization: Bearer $(sed -n 's/^AIMEM_HTTP_TOKEN=//p' "$ENVF")") "$URL/v1/access") || from_access=none
  for p in /proc/[0-9]*; do tr '\0' ' ' < "$p/cmdline" 2>/dev/null | grep -q '^/tmp/from-aimem serve' && kill "${p#/proc/}" 2>/dev/null || true; done
  sleep 2
  echo "observed: $FROM's binary on access schema $TO_ACCESS: health $from_health; GET /v1/access $from_access $(head -c 200 /tmp/from-access.out | tr -d '\n'); log: $(grep -m1 -o 'access schema [0-9]* is newer than supported schema [0-9]*' /tmp/from-access-serve.log)"
  [ "$(access_schema "$STATE")" = "$access_before" ] || fail "$FROM's binary changed the access store's schema version"
  grep -q "access schema $TO_ACCESS is newer than supported schema $FROM_ACCESS" /tmp/from-access-serve.log /tmp/from-access.out ||
    { cat /tmp/from-access-serve.log; fail "$FROM's binary did not refuse the access store as newer"; }
  [ "$from_health" = 200 ] || { cat /tmp/from-access-serve.log; fail "$FROM's binary did not answer health on the upgraded state"; }
  [ "$from_access" = 500 ] && grep -q '"access store unavailable"' /tmp/from-access.out ||
    fail "$FROM's binary answered the access list with $from_access, want 500 and the access store unavailable: $(head -c 300 /tmp/from-access.out)"
  echo "ok: $FROM's binary does not open the access store at schema $TO_ACCESS and left it at schema $access_before"
fi
if [ "$TO_MSG" -gt "$FROM_MSG" ]; then
  # One way: $FROM's own binary does not open the messages store at the
  # tree's schema, and leaves its version as it was.
  msg_before=$(msg_schema "$STATE")
  serve_line=$(tail -n 1 /tmp/upgrade.log | sed "s#$BIN serve#/tmp/from-aimem serve#")
  case "$serve_line" in *"/tmp/from-aimem serve"*) ;; *) fail "cannot point the serve line at $FROM's binary: $serve_line" ;; esac
  eval "$serve_line" > /tmp/from-msg-serve.log 2>&1 &
  for _ in $(seq 1 40); do [ "$(health)" = 200 ] && break; sleep 0.5; done
  if runuser -u sessiond -- env -u XDG_RUNTIME_DIR HOME=$H /tmp/from-aimem names list > /tmp/from-names.out 2>&1; then
    from_names=0
  else
    from_names=$?
  fi
  for p in /proc/[0-9]*; do tr '\0' ' ' < "$p/cmdline" 2>/dev/null | grep -q '^/tmp/from-aimem serve' && kill "${p#/proc/}" 2>/dev/null || true; done
  sleep 2
  echo "observed: $FROM's names list on messages schema $TO_MSG: exit $from_names: $(head -c 200 /tmp/from-names.out | tr -d '\n'); log: $(grep -m1 -o 'messages database has schema [0-9]*, newer than this binary.s [0-9]*' /tmp/from-msg-serve.log)"
  [ "$from_names" != 0 ] || fail "$FROM's binary listed the names of a messages store at schema $TO_MSG"
  grep -q "newer than this binary" /tmp/from-names.out /tmp/from-msg-serve.log || fail "$FROM's binary did not say the messages store is newer"
  [ "$(msg_schema "$STATE")" = "$msg_before" ] || fail "$FROM's binary changed the messages store's schema version"
  echo "ok: $FROM's binary does not open the messages store at schema $TO_MSG and left it at schema $msg_before"
fi
echo "PASS: hub upgrade $FROM -> $TO (this tree), the data read back, the state copy and the schema"
EOS

docker run --rm -e FROM="$FROM" -e TO="$TO" -e FROM_SCHEMA="$from_schema" -e TO_SCHEMA="$to_schema" \
  -e FROM_ACCESS="$from_access" -e TO_ACCESS="$to_access" -e FROM_MSG="$from_msg" -e TO_MSG="$to_msg" \
  -v "$tmp:/rel:ro" "$IMAGE" timeout 600 bash /rel/run.sh
