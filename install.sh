#!/usr/bin/env bash
# aimem installer. Idempotent; safe to re-run.
#
#   ./install.sh user               user-level install: binary -> ~/.local/bin,
#                                   systemd user unit (macOS: launchd user
#                                   agents), Claude Code user hooks,
#                                   OpenCode global plugin, Codex user hooks
#                                   + MCP registration
#   ./install.sh project [dir]      wire one project with the installed
#                                   binary's `aimem wire`: handoff template,
#                                   session-start handoff loading for all
#                                   clients, AGENTS.md protocol stub
#   ./install.sh uninstall-user     remove everything `user` installed
#
# After `user`: restart running OpenCode/Claude Code sessions to activate.
set -euo pipefail

REPO_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
BIN_DIR="${AIMEM_BIN_DIR:-$HOME/.local/bin}"
CLAUDE_SETTINGS="${AIMEM_CLAUDE_SETTINGS:-$HOME/.claude/settings.json}"
OC_PLUGIN_DIR="${AIMEM_OC_PLUGIN_DIR:-$HOME/.config/opencode/plugins}"
CODEX_HOME_DIR="${AIMEM_CODEX_HOME:-$HOME/.codex}"
UNIT_DIR="${AIMEM_UNIT_DIR:-$HOME/.config/systemd/user}"
SUBMIT_CMD='command -v aimem >/dev/null 2>&1 && aimem submit-claude || true'
FAILURE_RECALL_CMD='command -v aimem >/dev/null 2>&1 && aimem failure-recall || true'
# Codex space-splits hook commands and spawns them directly (no shell —
# verified against codex-cli 0.153: quoted paths fail, shell operators
# would too), so the command must be a bare program + args.
CODEX_SUBMIT_CMD='aimem submit-codex'
# The message delivery's hook at Codex's session start, new prompt, tool
# call and end of turn (docs/MESSAGES.md), the same command Claude Code runs.
CODEX_DELIVER_CMD='aimem deliver'
# Codex's message waiter (docs/MESSAGES.md, "The waiter in Codex"): an
# async entry at Codex's Stop that lives up to a day and wakes the session
# with a turn on Codex's control socket, and an entry at its end that
# removes the session's state. install.ps1 adds the same two on Windows.
CODEX_WAITER_CMD='aimem waiter'

say() { printf '==> %s\n' "$*"; }

# version_older A B: true when release A is older than release B. Both are
# vX.Y.Z; a build suffix (v0.4.0-3-gabc-dirty) is ignored. An empty A means
# a binary too old to answer `aimem version`, so it counts as older; an A
# with no numeric part (dev) is unknown and never counts as older.
version_older() {
  local a=${1#v} b=${2#v} i x y
  [ -n "$b" ] || return 1
  [ -n "$a" ] || return 0
  a=${a%%[!0-9.]*}; b=${b%%[!0-9.]*}
  [ -n "$a" ] || return 1
  IFS=. read -r -a x <<<"$a"; IFS=. read -r -a y <<<"$b"
  for i in 0 1 2; do
    [ "${x[$i]:-0}" -lt "${y[$i]:-0}" ] && return 0
    [ "${x[$i]:-0}" -gt "${y[$i]:-0}" ] && return 1
  done
  return 1
}
need() { command -v "$1" >/dev/null 2>&1 || { echo "error: $1 is required" >&2; exit 1; }; }

# BEGIN upgrade-transaction
# The upgrade transaction, kept identical in install.sh and install-hub.sh
# (internal/installer checks the two copies match). A schema move is
# one-way, so the state root is copied before the new binary first opens
# it, and a new binary that does not come up healthy at its own version is
# undone: the previous binary and the state copy both go back.
#
# The caller defines svc_stop and svc_start (this installation's service
# and timers, nothing else), aimem_as (runs a binary as the service's user,
# with the service's environment), AIMEM_BIN (the installed binary),
# STATE_ROOT_DEFAULT (the state root when neither the service nor the
# installed binary names one) and TXN_MANAGED=1 when svc_start really
# starts a service it can wait for.
txn_field() { # binary field: a string field of the running service's health
  aimem_as "$1" health 2>/dev/null | sed -n 's/.*"'"$2"'": *"\([^"]*\)".*/\1/p' | head -n 1
}
txn_copy() { # src dst: copy a state root without the service socket, modes kept
  (umask 077 && mkdir -p "$2") && (cd "$1" && tar -cf - --exclude=aimem.sock .) | (cd "$2" && tar -xpf -)
}
# txn_backup src dst: the pre-upgrade copy, taken with the service stopped.
# Another process of the service's user (an aimem command, a curation run
# started by hand) can still write the state root. A copy that changed
# while tar read it is never kept, not even when tar only warns ("file
# changed as we read it", exit 1): a database copied mid-write can be torn,
# and a torn backup is worse than none. Each try starts from an empty
# directory. The installer does not run lsof itself: on macOS a `lsof +D`
# could stall the upgrade for minutes, so the hint names the command.
txn_backup() {
  local try=1
  while :; do
    rm -rf "$2"
    if txn_copy "$1" "$2"; then return 0; fi
    [ "$try" -lt 3 ] || break
    echo "==> the copy failed (try $try of 3); copying again" >&2
    sleep 2
    try=$((try + 1))
  done
  rm -rf "$2"
  echo "If tar says a file changed as it read it, a process of the service's user writes $1 (an aimem command, a curation run; lsof +D $1 lists them): stop it, then re-run." >&2
  return 1
}
txn_wait() { # version: wait until the service answers health at that version
  local i=0 n=$(( ${AIMEM_UPGRADE_WAIT:-30} * 2 )) v
  while [ "$i" -lt "$n" ]; do
    v=$(txn_field "$AIMEM_BIN" version)
    if [ -n "$v" ] && { [ -z "$1" ] || [ "$v" = "$1" ]; }; then return 0; fi
    sleep 0.5
    i=$((i + 1))
  done
  return 1
}
# txn_copy_of root kind path: path is a state copy this transaction made,
# <root>.<kind>-<UTC stamp> exactly, and a real directory (not a symlink).
txn_copy_of() {
  local re='^[0-9]{8}T[0-9]{6}Z$' stamp=${3#"$1.$2-"}
  [ "$stamp" != "$3" ] && [[ $stamp =~ $re ]] && [ -d "$3" ] && [ ! -L "$3" ]
}
# txn_prune root: after a healthy upgrade, keep the newest two state copies
# of each kind (backup-, failed-) and remove the older ones. The fixed-width
# stamp makes the glob's order the copies' age. Nothing else beside the
# root is touched, and a copy that cannot be removed is only a warning.
txn_prune() {
  local root=$1 kind p n i
  for kind in backup failed; do
    n=0
    for p in "$root.$kind-"*; do
      if txn_copy_of "$root" "$kind" "$p"; then n=$((n + 1)); fi
    done
    i=0
    for p in "$root.$kind-"*; do
      txn_copy_of "$root" "$kind" "$p" || continue
      i=$((i + 1))
      [ "$i" -le $((n - 2)) ] || break
      if rm -rf -- "$p"; then
        printf '==> removed the old state copy %s\n' "$p"
      else
        echo "WARNING: could not remove the old state copy $p" >&2
      fi
    done
  done
  return 0
}
upgrade_txn() { # new-binary
  local new=$1 old_v new_v root ts t0 backup="" prev="$AIMEM_BIN.prev"
  new_v=$(aimem_as "$new" version 2>/dev/null | awk '{print $2}') || true
  old_v=$(aimem_as "$AIMEM_BIN" version 2>/dev/null | awk '{print $2}') || true
  # The running service knows its state root; a stopped one's binary
  # resolves it the same way it would (environment, then its env file).
  root=$(txn_field "$AIMEM_BIN" state_root) || true
  [ -n "$root" ] || root=$(aimem_as "$AIMEM_BIN" state-root 2>/dev/null | head -n 1) || true
  if [ "$TXN_MANAGED" != 1 ] && [ -n "$(txn_field "$AIMEM_BIN" status)" ]; then
    echo "ERROR: an aimem serve this installer does not manage is running; stop it, then re-run." >&2
    return 1
  fi
  [ -n "$root" ] || root=$STATE_ROOT_DEFAULT
  ts=$(date -u +%Y%m%dT%H%M%SZ)
  printf '==> upgrading aimem %s -> %s (state root %s)\n' "${old_v:-unknown}" "${new_v:-unknown}" "$root"
  [ "$TXN_MANAGED" != 1 ] || [ ! -d "$root" ] || printf '==> stopping the service for the state backup (%s MiB of state)\n' "$(du -sm "$root" 2>/dev/null | awk '{print $1}')"
  svc_stop
  if [ "$TXN_MANAGED" = 1 ] && [ -n "$(txn_field "$AIMEM_BIN" status)" ]; then
    svc_start
    echo "ERROR: an aimem serve still answers after the service was stopped (one started by hand?); stop it, then re-run. Nothing was changed." >&2
    return 1
  fi
  if [ -d "$root" ]; then
    backup="$root.backup-$ts"
    t0=$(date +%s)
    if ! txn_backup "$root" "$backup"; then
      svc_start
      echo "ERROR: could not copy the state root to $backup; nothing was changed." >&2
      return 1
    fi
    printf '==> state backup: %s (%ss)\n' "$backup" "$(( $(date +%s) - t0 ))"
  fi
  cp -p "$AIMEM_BIN" "$prev" && mv "$new" "$AIMEM_BIN" || {
    svc_start
    echo "ERROR: could not swap $AIMEM_BIN; the previous binary is still in place." >&2
    return 1
  }
  if [ "$TXN_MANAGED" != 1 ]; then
    rm -f "$prev"
    printf '==> upgraded aimem %s -> %s; no managed service here: start `aimem serve` yourself.\n' "${old_v:-unknown}" "${new_v:-unknown}"
    [ -z "$backup" ] || printf '==> to undo: put the previous release back and replace %s with %s\n' "$root" "$backup"
    return 0
  fi
  svc_start
  if txn_wait "$new_v"; then
    rm -f "$prev"
    printf '==> upgraded aimem %s -> %s; service healthy at %s\n' "${old_v:-unknown}" "$new_v" "$new_v"
    [ -z "$backup" ] || { printf '==> the state backup stays at %s; the installer keeps the newest two state copies\n' "$backup"; txn_prune "$root"; }
    return 0
  fi
  echo "ERROR: aimem ${new_v:-(new)} did not answer health at its version within ${AIMEM_UPGRADE_WAIT:-30}s; rolling back." >&2
  svc_stop
  mv "$prev" "$AIMEM_BIN"
  if [ -n "$backup" ]; then
    if ! { mv "$root" "$root.failed-$ts" && txn_copy "$backup" "$root"; }; then
      echo "ERROR: the previous binary is back, but the state root could not be restored: copy $backup to $root by hand before starting the service." >&2
      return 1
    fi
  fi
  svc_start
  if txn_wait "$old_v"; then
    echo "ROLLED BACK: aimem ${old_v:-unknown} is running again on the state copied before the upgrade${backup:+ ($backup; the state the failed upgrade left is in $root.failed-$ts)}." >&2
  else
    echo "ROLLED BACK: the previous binary and state are restored${backup:+ from $backup}, but the service does not answer health; check it." >&2
  fi
  return 1
}
# END upgrade-transaction

# opencode_too_old prints the installed OpenCode version and succeeds when
# it is a 1.x release before 1.18 (or a released 0.x). The plugin supports
# 1.18+ and 2.x from one file; loaders before 1.14 call every export as a
# function and stop OpenCode at startup on it. No opencode, an unreadable
# version, or a 0.0.0-<tag> snapshot build (current code, not an old
# release): not too old (install as before).
opencode_too_old() {
  command -v opencode >/dev/null 2>&1 || return 1
  local out
  out=$(opencode --version 2>/dev/null) || true
  # A bash regex, not a pipeline: under pipefail an early-closing reader
  # could fail the pipeline and wave an old OpenCode through.
  [[ $out =~ ([0-9]+)\.([0-9]+)(\.[0-9]+)? ]] || return 1
  local v=${BASH_REMATCH[0]} major=${BASH_REMATCH[1]} minor=${BASH_REMATCH[2]}
  case "$v" in 0.0.0|0.0) return 1 ;; esac
  printf '%s\n' "$v"
  [ "$major" -eq 0 ] || { [ "$major" -eq 1 ] && [ "$minor" -lt 18 ]; }
}

# BEGIN claude-hooks
# Merge one checkpoint hook entry into a hooks config, keyed on the marker
# string so re-runs and uninstalls find it. Never touches other hooks.
# Claude Code's settings.json and Codex's hooks.json share this block shape.
add_agent_hook() { # file event command status marker [matcher]
  local file=$1 event=$2 cmd=$3 status=$4 marker=$5 matcher=${6:-}
  mkdir -p "$(dirname "$file")"
  [ -s "$file" ] || echo '{}' > "$file"
  jq -e . "$file" >/dev/null || { echo "error: $file is not valid JSON; fix it first" >&2; exit 1; }
  local tmp
  tmp=$(mktemp)
  jq --arg ev "$event" --arg cmd "$cmd" --arg st "$status" --arg mk "$marker" --arg mt "$matcher" '
    .hooks[$ev] = ((.hooks[$ev] // []) |
      if ([.[] | .hooks[]? | .command // ""] | any(contains($mk)))
      then .
      else . + [(if $mt == "" then {} else {"matcher":$mt} end) +
        {"hooks":[{"type":"command","command":$cmd,"timeout":10,"statusMessage":$st}]}]
      end)' "$file" > "$tmp" && mv "$tmp" "$file"
}

add_claude_hook() { # file event command status
  add_agent_hook "$1" "$2" "$3" "$4" "aimem submit-claude"
}

remove_claude_hooks() { # file
  local file=$1
  [ -s "$file" ] || return 0
  local tmp
  tmp=$(mktemp)
  jq '
    if .hooks then
      .hooks |= with_entries(
        .value |= map(select(
          ([.hooks[]? | .command // ""] | any(contains("aimem submit-claude") or contains("aimem failure-recall"))) | not
        ))
      ) | .hooks |= with_entries(select(.value | length > 0))
      | if (.hooks | length) == 0 then del(.hooks) else . end
    else . end' "$file" > "$tmp" && mv "$tmp" "$file"
}
# END claude-hooks

remove_codex_hooks() { # file marker
  local file=$1 marker=$2
  [ -s "$file" ] || return 0
  local tmp
  tmp=$(mktemp)
  jq --arg mk "$marker" '
    if .hooks then
      .hooks |= with_entries(
        .value |= map(select(
          ([.hooks[]? | .command // ""] | any(contains($mk))) | not
        ))
      ) | .hooks |= with_entries(select(.value | length > 0))
      | if (.hooks | length) == 0 then del(.hooks) else . end
    else . end' "$file" > "$tmp" && mv "$tmp" "$file"
}

# The message delivery's Codex hooks are found by their exact command, never
# by a substring: a person's own command that mentions "aimem deliver" (a
# wrapper, an audit tool's arguments) is theirs, so it is neither taken for
# aimem's entry at install nor removed with it. Removal takes out aimem's
# handler alone, keeps any sibling in its group, and drops a group, an event
# or the hooks key only when aimem's removal emptied it.
add_exact_agent_hook() { # file event command status [timeout async]
  local file=$1 event=$2 cmd=$3 status=$4 timeout=${5:-10} async=${6:-false}
  mkdir -p "$(dirname "$file")"
  [ -s "$file" ] || echo '{}' > "$file"
  jq -e . "$file" >/dev/null || { echo "error: $file is not valid JSON; fix it first" >&2; exit 1; }
  local tmp
  tmp=$(mktemp)
  jq --arg ev "$event" --arg cmd "$cmd" --arg st "$status" --argjson to "$timeout" --argjson isAsync "$async" '
    .hooks[$ev] = ((.hooks[$ev] // []) |
      if any(.[]; any(.hooks[]?; .command == $cmd))
      then .
      else . + [{"hooks":[{"type":"command","command":$cmd,"timeout":$to}
        + (if $isAsync then {"async":true} else {} end)
        + (if $st == "" then {} else {"statusMessage":$st} end)]}]
      end)' "$file" > "$tmp" && mv "$tmp" "$file"
}

remove_exact_agent_hook() { # file command
  local file=$1 cmd=$2
  [ -s "$file" ] || return 0
  local tmp
  tmp=$(mktemp)
  jq --arg cmd "$cmd" '
    def ours: any(.hooks[]?; .command == $cmd);
    if (.hooks | type) == "object" and any(.hooks[]; type == "array" and any(.[]; ours)) then
      .hooks |= with_entries(
        if (.value | type) == "array" and any(.value[]; ours) then
          .value |= map(if ours then (.hooks |= map(select(.command != $cmd))) | select(.hooks | length > 0) else . end)
          | select(.value | length > 0)
        else . end)
      | if (.hooks | length) == 0 then del(.hooks) else . end
    else . end' "$file" > "$tmp" && mv "$tmp" "$file"
}

# service_kind prints the service manager this installation uses: systemd
# user units on Linux, launchd user agents on macOS, or none.
# AIMEM_NO_SERVICE=1 (or the older AIMEM_NO_SYSTEMD=1) keeps the manual mode.
service_kind() {
  if [ "${AIMEM_NO_SERVICE:-0}" = 1 ] || [ "${AIMEM_NO_SYSTEMD:-0}" = 1 ]; then
    echo none
  elif [ "$(uname -s)" = Darwin ]; then
    if command -v launchctl >/dev/null 2>&1; then echo launchd; else echo none; fi
  elif command -v systemctl >/dev/null 2>&1; then
    echo systemd
  else
    echo none
  fi
}

# BEGIN launchd-agents
# macOS: two launchd user agents in the login session's gui domain. The
# serve agent starts at login and is restarted if it fails; the sync agent
# runs `aimem sync` every 10 minutes, the Linux timer's cadence. Both read
# ~/.config/aimem/env through the binary itself, as the systemd units do.
LAUNCHD_DIR="${AIMEM_LAUNCHD_DIR:-$HOME/Library/LaunchAgents}"
LAUNCHD_LABEL="${AIMEM_LAUNCHD_LABEL:-io.github.blackvs.aimem}"
LAUNCHD_SYNC_LABEL="$LAUNCHD_LABEL.sync"
LAUNCHD_LOG_DIR="${AIMEM_LAUNCHD_LOG_DIR:-$HOME/Library/Logs/aimem}"
launchd_domain() { echo "gui/$(id -u)"; }
launchd_plist() { echo "$LAUNCHD_DIR/$1.plist"; } # label
xml_text() { printf '%s' "$1" | sed -e 's/&/\&amp;/g' -e 's/</\&lt;/g' -e 's/>/\&gt;/g'; }
# launchd_write label serve|sync program args...: writes the agent's plist.
launchd_write() {
  local label=$1 kind=$2 a
  shift 2
  mkdir -p "$LAUNCHD_DIR" "$LAUNCHD_LOG_DIR"
  {
    printf '<?xml version="1.0" encoding="UTF-8"?>\n'
    printf '<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">\n'
    printf '<plist version="1.0">\n<dict>\n'
    printf '  <key>Label</key>\n  <string>%s</string>\n' "$(xml_text "$label")"
    printf '  <key>ProgramArguments</key>\n  <array>\n'
    for a in "$@"; do printf '    <string>%s</string>\n' "$(xml_text "$a")"; done
    printf '  </array>\n'
    # 63 is umask 0077, as the systemd unit's UMask.
    printf '  <key>Umask</key>\n  <integer>63</integer>\n'
    if [ "$kind" = serve ]; then
      printf '  <key>RunAtLoad</key>\n  <true/>\n'
      # Restart on failure, as the systemd unit's Restart=on-failure.
      printf '  <key>KeepAlive</key>\n  <dict>\n    <key>SuccessfulExit</key>\n    <false/>\n  </dict>\n'
    else
      printf '  <key>StartInterval</key>\n  <integer>600</integer>\n'
      if [ -n "${AIMEM_SSH_OPTS:-}" ]; then
        printf '  <key>EnvironmentVariables</key>\n  <dict>\n    <key>AIMEM_SSH_OPTS</key>\n    <string>%s</string>\n  </dict>\n' \
          "$(xml_text "$AIMEM_SSH_OPTS")"
      fi
    fi
    printf '  <key>StandardOutPath</key>\n  <string>%s</string>\n' "$(xml_text "$LAUNCHD_LOG_DIR/$kind.log")"
    printf '  <key>StandardErrorPath</key>\n  <string>%s</string>\n' "$(xml_text "$LAUNCHD_LOG_DIR/$kind.log")"
    printf '</dict>\n</plist>\n'
  } > "$(launchd_plist "$label").tmp"
  mv "$(launchd_plist "$label").tmp" "$(launchd_plist "$label")"
}
# launchd_usable: a login session whose gui domain can take agents. Over ssh
# without one, the agents load at the next login instead.
launchd_usable() { launchctl print "$(launchd_domain)" >/dev/null 2>&1; }
launchd_loaded() { launchctl print "$(launchd_domain)/$1" >/dev/null 2>&1; } # label
launchd_stop() { launchctl bootout "$(launchd_domain)/$1" >/dev/null 2>&1 || true; } # label
# launchd_start label: (re)loads the agent from its plist, so a changed
# plist takes effect.
launchd_start() {
  launchd_stop "$1"
  launchctl bootstrap "$(launchd_domain)" "$(launchd_plist "$1")"
}
# END launchd-agents

# The client's service hooks for upgrade_txn: the systemd user unit and the
# sync timer of this installation, or its two launchd agents. Without a
# service manager there is nothing to stop.
SERVICE_KIND=none
SYNC_WAS_ACTIVE=0
svc_stop() {
  [ "$TXN_MANAGED" = 1 ] || return 0
  if [ "$SERVICE_KIND" = launchd ]; then
    launchd_stop "$LAUNCHD_SYNC_LABEL"
    launchd_stop "$LAUNCHD_LABEL"
    # bootout signals the process; the state copy waits until it is gone.
    local i=0
    while [ "$i" -lt 20 ] && [ -n "$(txn_field "$AIMEM_BIN" status)" ]; do sleep 0.5; i=$((i + 1)); done
    return 0
  fi
  if systemctl --user is-active --quiet aimem-sync.timer; then SYNC_WAS_ACTIVE=1; fi
  systemctl --user stop aimem-sync.timer aimem-sync.service aimem.service 2>/dev/null || true
}
# svc_reset clears the unit's failed state and its start rate-limit
# counter before a start the installer makes on purpose. Restart=on-failure
# counts a crash loop's restarts against systemd's start limit (5 in 10 s);
# an upgrade's or a rollback's own start right after such a loop would be
# refused as "attempted too often". The limit still bounds a crash loop
# that follows this start. A unit not loaded yet makes it fail; that is
# dropped.
svc_reset() { systemctl --user reset-failed aimem.service 2>/dev/null || true; }
svc_start() {
  [ "$TXN_MANAGED" = 1 ] || return 0
  if [ "$SERVICE_KIND" = launchd ]; then
    launchd_start "$LAUNCHD_LABEL" || true
    launchd_start "$LAUNCHD_SYNC_LABEL" || true
    return 0
  fi
  svc_reset
  systemctl --user restart aimem.service || true
  if [ "$SYNC_WAS_ACTIVE" = 1 ]; then systemctl --user start aimem-sync.timer || true; fi
}
aimem_as() { "$@"; }

install_user() {
  need jq
  mkdir -p "$BIN_DIR"
  # Prebuilt binary (dropped in by boot.sh from a release asset) wins; the
  # Go toolchain is only needed when building from source.
  local prebuilt="${AIMEM_PREBUILT:-$REPO_DIR/bin/linux-amd64/aimem}"
  if [ -x "$prebuilt" ]; then
    say "installing prebuilt binary"
    cp "$prebuilt" "$BIN_DIR/aimem.new"
  else
    need go
    say "building aimem"
    (cd "$REPO_DIR" && go build \
      -ldflags "-X main.version=$(git -C "$REPO_DIR" describe --tags --always --dirty 2>/dev/null || echo dev)" \
      -o "$BIN_DIR/aimem.new" ./cmd/aimem)
  fi
  TXN_MANAGED=0
  SERVICE_KIND=$(service_kind)
  if [ "$SERVICE_KIND" = launchd ]; then
    if launchd_usable; then TXN_MANAGED=1; fi
    # A serve started by hand (before this installer managed one) holds
    # the socket the agent needs. It is stopped by the person who started
    # it, never by name from here. The check runs before any agent is
    # written, so a refusal leaves everything as it was.
    if [ "$TXN_MANAGED" = 1 ] && [ -e "$BIN_DIR/aimem" ] && ! launchd_loaded "$LAUNCHD_LABEL" &&
      [ -n "$(aimem_as "$BIN_DIR/aimem" health 2>/dev/null | sed -n 's/.*"status": *"\([^"]*\)".*/\1/p' | head -n 1)" ]; then
      rm -f "$BIN_DIR/aimem.new"
      echo "ERROR: an aimem serve started by hand is running. Stop it (for example: kill <its pid>, from ps -x | grep 'aimem serve'), then re-run: from now on the launchd agent runs it." >&2
      exit 1
    fi
    say "launchd user agents -> $(launchd_plist "$LAUNCHD_LABEL"), $(launchd_plist "$LAUNCHD_SYNC_LABEL")"
    launchd_write "$LAUNCHD_LABEL" serve "$BIN_DIR/aimem" serve
    # An existing sync agent keeps its command: `enable-sync <ssh-dest>`
    # may have pointed it at one hub.
    [ -f "$(launchd_plist "$LAUNCHD_SYNC_LABEL")" ] ||
      launchd_write "$LAUNCHD_SYNC_LABEL" sync "$BIN_DIR/aimem" sync --all-hubs
    [ "$TXN_MANAGED" = 1 ] ||
      say "no login session for launchd ($(launchd_domain)); the agents load at your next login"
  elif [ "$SERVICE_KIND" = systemd ]; then
    TXN_MANAGED=1
    say "systemd user unit -> $UNIT_DIR/aimem.service"
    mkdir -p "$UNIT_DIR"
    cat > "$UNIT_DIR/aimem.service" <<EOF
[Unit]
Description=aimem - local coding-session recovery and memory service

[Service]
EnvironmentFile=-%h/.config/aimem/env
ExecStart=$BIN_DIR/aimem serve
Restart=on-failure
RestartSec=2
UMask=0077

[Install]
WantedBy=default.target
EOF
    systemctl --user daemon-reload
    systemctl --user enable aimem
  fi
  if [ -e "$BIN_DIR/aimem" ]; then
    # An existing installation: back up its state, swap, and roll back
    # binary and state together if the new release does not come up.
    AIMEM_BIN="$BIN_DIR/aimem"
    STATE_ROOT_DEFAULT=${AIMEM_STATE_DIR:-${XDG_STATE_HOME:-$HOME/.local/state}/aimem}
    upgrade_txn "$BIN_DIR/aimem.new" || exit 1
  else
    mv "$BIN_DIR/aimem.new" "$BIN_DIR/aimem"
    if [ "$TXN_MANAGED" = 1 ] && [ "$SERVICE_KIND" = launchd ]; then
      AIMEM_BIN="$BIN_DIR/aimem"
      svc_start
      AIMEM_UPGRADE_WAIT=${AIMEM_UPGRADE_WAIT:-10} txn_wait "" && say "service healthy" \
        || echo "warning: service not answering yet; check: launchctl print $(launchd_domain)/$LAUNCHD_LABEL" >&2
    elif [ "$TXN_MANAGED" = 1 ]; then
      svc_reset
      systemctl --user restart aimem
      sleep 0.5
      "$BIN_DIR/aimem" health >/dev/null && say "service healthy" \
        || echo "warning: service not answering yet; check: systemctl --user status aimem" >&2
    fi
  fi
  say "installed $BIN_DIR/aimem"
  case ":$PATH:" in *":$BIN_DIR:"*) ;; *) echo "warning: $BIN_DIR is not on PATH" >&2 ;; esac

  say "Claude Code user hooks -> $CLAUDE_SETTINGS"
  add_claude_hook "$CLAUDE_SETTINGS" Stop        "$SUBMIT_CMD" "Checkpointing turn"
  add_claude_hook "$CLAUDE_SETTINGS" StopFailure "$SUBMIT_CMD" "Checkpointing failed turn"
  add_claude_hook "$CLAUDE_SETTINGS" PreCompact  "$SUBMIT_CMD" "Journaling compaction marker"
  add_agent_hook "$CLAUDE_SETTINGS" PostToolUseFailure "$FAILURE_RECALL_CMD" \
    "Recalling aimem for the failure" "aimem failure-recall" Bash

  local oc_old
  if oc_old=$(opencode_too_old); then
    echo "warning: OpenCode $oc_old is older than 1.18, the oldest release this aimem plugin" \
      "supports (before 1.14 it would stop OpenCode at startup), so $OC_PLUGIN_DIR/aimem.ts" \
      "was not installed or updated. Upgrade OpenCode, then re-run this install." >&2
  else
    # An unchanged plugin is not written again: OpenCode reloads the plugin
    # when its file is replaced, which ends every waiter of a running
    # OpenCode until each session's next prompt (docs/MESSAGES.md).
    if cmp -s "$REPO_DIR/.opencode/plugin/aimem.ts" "$OC_PLUGIN_DIR/aimem.ts" 2>/dev/null; then
      say "OpenCode global plugin unchanged: $OC_PLUGIN_DIR/aimem.ts"
    else
      say "OpenCode global plugin -> $OC_PLUGIN_DIR/aimem.ts"
      mkdir -p "$OC_PLUGIN_DIR"
      cp "$REPO_DIR/.opencode/plugin/aimem.ts" "$OC_PLUGIN_DIR/aimem.ts"
    fi
  fi

  # Codex CLI: same checkpoint hooks, user-level (loads regardless of
  # project trust). Codex has no StopFailure; Stop + PreCompact cover
  # the journal. Wired even when codex is absent — the config is inert
  # until Codex reads it, matching how the other clients are handled.
  local codex_hooks="$CODEX_HOME_DIR/hooks.json"
  say "Codex user hooks -> $codex_hooks"
  add_agent_hook "$codex_hooks" Stop       "$CODEX_SUBMIT_CMD" "Checkpointing turn" "aimem submit-codex"
  add_agent_hook "$codex_hooks" PreCompact "$CODEX_SUBMIT_CMD" "Journaling compaction marker" "aimem submit-codex"
  add_exact_agent_hook "$codex_hooks" SessionStart     "$CODEX_DELIVER_CMD" "Checking messages from other agents"
  add_exact_agent_hook "$codex_hooks" UserPromptSubmit "$CODEX_DELIVER_CMD" "Checking messages from other agents"
  add_exact_agent_hook "$codex_hooks" Stop             "$CODEX_DELIVER_CMD" "Checking messages from other agents"
  # After each tool call, for critical messages only. It shows no status
  # line, and its own limit of a second is below this timeout.
  add_exact_agent_hook "$codex_hooks" PostToolUse      "$CODEX_DELIVER_CMD" "" 5
  add_exact_agent_hook "$codex_hooks" Stop             "$CODEX_WAITER_CMD" "" 86400 true
  # Codex clamps a SessionEnd hook to 3 s (and lists a larger timeout as
  # an issue on its hooks page), so the entries ask for exactly that. The
  # delivery's entry releases the session's claim of the name at its end
  # (docs/MESSAGES.md, "Codex: the end of a session").
  add_exact_agent_hook "$codex_hooks" SessionEnd       "$CODEX_DELIVER_CMD" "" 3
  add_exact_agent_hook "$codex_hooks" SessionEnd       "$CODEX_WAITER_CMD" "" 3
  # MCP recall facade: Codex registers MCP servers globally in
  # ~/.codex/config.toml. Prefer the official CLI writer; the guarded
  # TOML append is the fallback BOTH when codex is off PATH and when
  # `codex mcp add` fails (an old codex without the subcommand must not
  # be reported as wired). The guard also matches hand-written spellings
  # (quoted key, inline table) — a missed match would append a duplicate
  # key and break the user's whole config.toml parse.
  local mcp_done=0
  if command -v codex >/dev/null 2>&1; then
    if codex mcp get aimem >/dev/null 2>&1 || codex mcp add aimem -- aimem mcp; then
      mcp_done=1
    else
      echo "warning: codex mcp add failed; falling back to config.toml append" >&2
    fi
  fi
  if [ "$mcp_done" != 1 ]; then
    local codex_toml="$CODEX_HOME_DIR/config.toml"
    if ! grep -Eq '^\[mcp_servers\."?aimem"?\]|^[[:space:]]*"?aimem"?[[:space:]]*=[[:space:]]*\{' "$codex_toml" 2>/dev/null; then
      mkdir -p "$CODEX_HOME_DIR"
      printf '\n[mcp_servers.aimem]\ncommand = "aimem"\nargs = ["mcp"]\n' >> "$codex_toml"
    fi
  fi
  say "Codex wired (first Codex run will ask once to trust the new hooks)"
  say "Codex: until a person has trusted these hooks, Codex runs none of them: no message from other agents is delivered and nothing says so (docs/MESSAGES.md)"

  if [ "$TXN_MANAGED" = 1 ]; then
    "$BIN_DIR/aimem" spool-flush >/dev/null 2>&1 || true
  elif [ "$SERVICE_KIND" = launchd ]; then
    say "the launchd agents load at your next login; until then run 'aimem serve' manually"
  else
    say "skipping the service manager (unavailable, AIMEM_NO_SERVICE=1 or AIMEM_NO_SYSTEMD=1); run 'aimem serve' manually"
  fi

  # Whether a session may call aimem's message tools (send, find) without
  # asking is the operator's answer: asked once per client on a terminal,
  # default no, or given by AIMEM_MESSAGE_TOOLS; with neither, nothing
  # changes (docs/MESSAGES.md, "Letting a woken session reply").
  local perm_in=/dev/null
  if ( : </dev/tty ) 2>/dev/null; then perm_in=/dev/tty; fi
  "$BIN_DIR/aimem" permissions setup <"$perm_in" \
    || echo "warning: aimem permissions setup failed; run it again with: aimem permissions setup" >&2

  say "user install done. Restart running OpenCode, Claude Code, and Codex sessions to activate."
  say "OpenCode 2.x keeps a background server that holds the plugin it loaded: run \`opencode service restart\` once to load this one."
}

install_project() {
  local dir="${1:-.}"
  dir="$(cd "$dir" && pwd)"
  if is_home "$dir"; then
    echo "error: refusing to wire the home directory $dir as a project: Claude Code would read its CLAUDE.md in every session under it. Run this inside a project directory." >&2
    return 1
  fi
  say "wiring project $dir"
  # The binary owns the project part (`aimem wire`), the same for both
  # installers. AIMEM_PROJECT and AIMEM_GROUPS pre-declare a new project's
  # pinned id and shared knowledge groups; an existing .aimem.json keeps its own.
  local bin="$BIN_DIR/aimem"
  if [ ! -x "$bin" ]; then
    bin=$(command -v aimem) || { echo "error: aimem is not installed; run ./install.sh user first" >&2; return 1; }
  fi
  local args=(wire "$dir")
  if [ ! -f "$dir/.aimem.json" ]; then
    if [ -n "${AIMEM_PROJECT:-}" ]; then args+=(--project "$AIMEM_PROJECT"); fi
    if [ -n "${AIMEM_GROUPS:-}" ]; then args+=(--groups "$AIMEM_GROUPS"); fi
  fi
  local rc=0
  "$bin" "${args[@]}" || rc=$?
  if [ "$rc" = 2 ]; then
    echo "error: the installed aimem ($bin) has no \`aimem wire\`; re-run with AIMEM_REINSTALL=1 to install the current release" >&2
    return 1
  fi
  if [ "$rc" != 0 ]; then
    echo "error: aimem is installed, but $dir was not wired: the aimem wire message above says why and what to do next" >&2
    return 1
  fi
}

# deploy-server: run LOCALLY to provision a hub over ssh. Cross-builds a
# static binary (no Go needed on the server), installs it with a systemd
# user unit, and enables the service. The server only journals and syncs —
# no client hooks or plugins are installed there.
deploy_server() {
  need go; need ssh; need scp
  local dest="${1:?usage: $0 deploy-server <ssh-destination>}"
  local sshopts=${AIMEM_SSH_OPTS:-}
  say "cross-building static binary"
  (cd "$REPO_DIR" && CGO_ENABLED=0 go build \
    -ldflags "-X main.version=$(git -C "$REPO_DIR" describe --tags --always --dirty 2>/dev/null || echo dev)" \
    -o /tmp/aimem-deploy ./cmd/aimem)
  say "copying to $dest"
  # shellcheck disable=SC2086
  scp -q $sshopts /tmp/aimem-deploy "$dest:aimem.new"
  rm -f /tmp/aimem-deploy
  say "installing on $dest"
  # shellcheck disable=SC2086
  ssh $sshopts "$dest" 'bash -s' <<'EOF'
set -euo pipefail
mkdir -p ~/.local/bin ~/.config/systemd/user
mv ~/aimem.new ~/.local/bin/aimem
chmod 755 ~/.local/bin/aimem
grep -q '\.local/bin' ~/.profile 2>/dev/null || echo 'export PATH="$HOME/.local/bin:$PATH"' >> ~/.profile
# sync arrives over non-login ssh: make sure the binary is on that PATH too
grep -q '\.local/bin' ~/.bashrc 2>/dev/null || sed -i '1i export PATH="$HOME/.local/bin:$PATH"' ~/.bashrc 2>/dev/null || true
cat > ~/.config/systemd/user/aimem.service <<UNIT
[Unit]
Description=aimem - session journal hub

[Service]
EnvironmentFile=-%h/.config/aimem/env
ExecStart=%h/.local/bin/aimem serve
Restart=on-failure
RestartSec=2
UMask=0077

[Install]
WantedBy=default.target
UNIT
mkdir -p ~/.config/aimem
systemctl --user daemon-reload
systemctl --user enable aimem
systemctl --user restart aimem
sleep 0.5
~/.local/bin/aimem health
EOF
  say "hub deployed. IMPORTANT: enable lingering on the server so the service"
  say "survives logout/reboot:  sudo loginctl enable-linger \$USER   (run on $dest)"
  say "then from each client machine:  aimem sync $dest"
}

# enable-sync: periodic journal sync from this machine to the hub via a
# systemd user timer. AIMEM_SSH_OPTS at install time is baked into the
# unit so unattended runs use the dedicated key.
enable_sync() {
  # No argument: sync every configured hub over its API (or its ssh
  # destination, for hubs that still have one) — DESIGN-hub-sync. An
  # explicit ssh destination keeps the legacy single-peer form.
  local dest="${1:-}"
  local synccmd="sync --all-hubs" desc="all configured hubs"
  if [ -n "$dest" ]; then synccmd="sync $dest"; desc="$dest"; fi
  if [ "$(service_kind)" = launchd ]; then
    # shellcheck disable=SC2086 # synccmd is the subcommand and its words
    launchd_write "$LAUNCHD_SYNC_LABEL" sync "$BIN_DIR/aimem" $synccmd
    if launchd_usable; then
      launchd_start "$LAUNCHD_SYNC_LABEL"
      say "sync agent enabled: every ~10min to $desc"
    else
      say "sync agent written: it runs every ~10min to $desc from your next login"
    fi
    return 0
  fi
  mkdir -p "$UNIT_DIR"
  cat > "$UNIT_DIR/aimem-sync.service" <<EOF
[Unit]
Description=aimem journal sync to $desc

[Service]
Type=oneshot
Environment="AIMEM_SSH_OPTS=${AIMEM_SSH_OPTS:-}"
EnvironmentFile=-%h/.config/aimem/env
ExecStart=$BIN_DIR/aimem $synccmd
EOF
  cat > "$UNIT_DIR/aimem-sync.timer" <<EOF
[Unit]
Description=periodic aimem journal sync

[Timer]
OnBootSec=2min
OnUnitActiveSec=10min
RandomizedDelaySec=1min

[Install]
WantedBy=timers.target
EOF
  systemctl --user daemon-reload
  systemctl --user enable --now aimem-sync.timer
  say "sync timer enabled: every ~10min to $desc"
}

# BEGIN wire-decision
# is_home dir: is dir the user's home directory?
is_home() { [ "$(cd "$1" && pwd -P)" = "$(cd "$HOME" && pwd -P)" ]; }

# wire_skip_reason dir was-installed: prints nothing when bootstrap wires
# dir as a project, otherwise why it does not. An upgrade wires only a
# project that already has its .aimem.json, so the one-liner can upgrade
# from any directory; a fresh install wires the directory it runs in.
wire_skip_reason() {
  if [ "${AIMEM_USER_ONLY:-0}" = 1 ]; then
    echo "AIMEM_USER_ONLY=1"
  elif is_home "$1"; then
    echo "$1 is the home directory, which is never wired as a project"
  elif [ "$2" = 1 ] && [ ! -f "$1/.aimem.json" ]; then
    echo "aimem was already installed and $1 has no .aimem.json"
  fi
}
# END wire-decision

# bootstrap: the boot.sh one-liner entrypoint: user-level install or
# upgrade when aimem is missing, forced or older, optional hub push config
# from env (AIMEM_HUB_URL / AIMEM_HUB_TOKEN), then wiring of the current
# project unless wire_skip_reason says otherwise.
bootstrap() {
  local dir="${1:-$PWD}"
  local installed=0
  if command -v aimem >/dev/null 2>&1 || [ -x "$BIN_DIR/aimem" ]; then installed=1; fi
  # User-level install when aimem is missing, forced, or older than the
  # release boot.sh is installing (AIMEM_TARGET_VERSION).
  local have="" why=""
  if ! command -v aimem >/dev/null 2>&1; then
    why="not installed"
  elif [ "${AIMEM_REINSTALL:-0}" = 1 ]; then
    why="AIMEM_REINSTALL=1"
  else
    have=$(aimem version 2>/dev/null | awk '{print $2}' || true)
    if version_older "$have" "${AIMEM_TARGET_VERSION:-}"; then
      why="installed ${have:-(no version)} is older than $AIMEM_TARGET_VERSION"
    fi
  fi
  if [ -n "$why" ]; then
    say "user install: $why"
    install_user
  else
    say "aimem ${have:-} already on PATH ($(command -v aimem))${AIMEM_TARGET_VERSION:+ and not older than $AIMEM_TARGET_VERSION}; skipping user install (AIMEM_REINSTALL=1 to force)"
  fi
  if [ -n "${AIMEM_HUB_URL:-}" ] && [ -n "${AIMEM_HUB_TOKEN:-}" ]; then
    "$BIN_DIR/aimem" hub "$AIMEM_HUB_URL" "$AIMEM_HUB_TOKEN" && say "hub push configured: $AIMEM_HUB_URL"
  fi
  local skip
  skip=$(wire_skip_reason "$dir" "$installed")
  if [ -n "$skip" ]; then
    say "user level only, no project wired: $skip"
    say "to wire a project, run \`aimem wire\` in the project directory"
    say "bootstrap done. Restart Claude Code / OpenCode sessions to activate."
    return
  fi
  install_project "$dir"
  say "bootstrap done. Restart Claude Code / OpenCode sessions in $dir to activate."
}

uninstall_user() {
  need jq
  if command -v systemctl >/dev/null 2>&1; then
    systemctl --user disable --now aimem 2>/dev/null || true
  fi
  if [ "$(uname -s)" = Darwin ] && command -v launchctl >/dev/null 2>&1; then
    launchd_stop "$LAUNCHD_SYNC_LABEL"
    launchd_stop "$LAUNCHD_LABEL"
  fi
  rm -f "$(launchd_plist "$LAUNCHD_LABEL")" "$(launchd_plist "$LAUNCHD_SYNC_LABEL")"
  # Take out the permission entries aimem wrote while aimem, which reads
  # its record of them, is still installed; a person's own entries stay.
  if [ -x "$BIN_DIR/aimem" ]; then
    "$BIN_DIR/aimem" permissions revoke --forget all \
      || echo "warning: aimem permissions revoke failed; remove aimem's entries by hand (docs/MESSAGES.md)" >&2
  fi
  rm -f "$UNIT_DIR/aimem.service" "$BIN_DIR/aimem" "$OC_PLUGIN_DIR/aimem.ts"
  remove_claude_hooks "$CLAUDE_SETTINGS"
  remove_codex_hooks "$CODEX_HOME_DIR/hooks.json" "aimem submit-codex"
  remove_exact_agent_hook "$CODEX_HOME_DIR/hooks.json" "$CODEX_DELIVER_CMD"
  remove_exact_agent_hook "$CODEX_HOME_DIR/hooks.json" "$CODEX_WAITER_CMD"
  if command -v codex >/dev/null 2>&1; then
    codex mcp remove aimem >/dev/null 2>&1 || true
  fi
  # The TOML-append fallback registration must come out here too — the
  # `codex mcp remove` above only runs when codex is on PATH, which is
  # exactly the case in which the fallback was NOT used. Drop our exact
  # table (header to the next table header).
  local codex_toml="$CODEX_HOME_DIR/config.toml"
  if [ -f "$codex_toml" ] && grep -q '^\[mcp_servers\.aimem\]' "$codex_toml"; then
    local tmp
    tmp=$(mktemp)
    awk '/^\[mcp_servers\.aimem\]/{drop=1;next} drop&&/^\[/{drop=0} !drop' \
      "$codex_toml" > "$tmp" && mv "$tmp" "$codex_toml"
  fi
  say "user install removed (journal data in ~/.local/state/aimem left untouched)"
}

case "${1:-user}" in
  user) install_user ;;
  project) install_project "${2:-.}" ;;
  bootstrap) bootstrap "${2:-$PWD}" ;;
  deploy-server) deploy_server "${2:-}" ;;
  enable-sync) enable_sync "${2:-}" ;;
  uninstall-user) uninstall_user ;;
  *) echo "usage: $0 [user|project [dir]|bootstrap [dir]|deploy-server <ssh-dest>|enable-sync [ssh-dest]|uninstall-user]" >&2; exit 2 ;;
esac
