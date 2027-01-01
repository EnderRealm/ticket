#!/bin/bash
# Installs or removes the launchd jobs that run `tk server` on this machine:
# the server, the watchdog that starts it when launchd does not, and the
# updater that installs each new release for it. Both can be repeated.
# docs/rollout-hosted-tk.md has the service HOME they need, and how to stop and
# start the server.
#
#   deploy/launchd/tk-server-job.sh install
#   deploy/launchd/tk-server-job.sh uninstall
#   deploy/launchd/tk-server-job.sh pause     stop installing releases
#   deploy/launchd/tk-server-job.sh resume
#
# install leaves a server alone that is loaded from an equivalent definition.
# One whose definition differs is replaced, which restarts it. The watchdog and
# the updater are always replaced; an update installs only a tk, so a change to
# the scripts here reaches the machine through install alone. The server runs
# $SVC/bin/tk, which install copies from TK when there is none and never
# replaces. uninstall leaves the service HOME as it is, but for the scripts.
# Neither runs beside an update.
#
# TK, by default Homebrew's tk, and RELEASES, the page the updater reads
# releases from, can be overridden beside what tk-server-launchd.sh lists.

set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=tk-server-launchd.sh
source "$here/tk-server-launchd.sh"

TK="${TK:-/opt/homebrew/bin/tk}"
RELEASES="${RELEASES:-https://github.com/EnderRealm/ticket/releases}"
WATCHDOG="$LABEL-watchdog"
UPDATER="$LABEL-updater"
scripts="tk-server-launchd.sh tk-server-watchdog.sh tk-server-updater.sh"

fail() {
  echo "tk-server-job: $1" >&2
  exit 1
}

no_update() {
  lock 30 || fail "an update is running; try again when $updater_log says how it ended"
}

healthy() {
  curl -fsS -m 5 "http://$LISTEN/healthz" >/dev/null 2>&1
}

render() {
  sed -e "s|@LABEL@|$LABEL|g" -e "s|@SVC@|$SVC|g" -e "s|@LISTEN@|$LISTEN|g" -e "s|@HOME@|$HOME|g" -e "s|@RELEASES@|$RELEASES|g" "$here/$1" >"$2"
  plutil -lint -s "$2" || fail "$1 does not render to a valid plist"
}

# same compares what two plists say, whatever their layout.
same() {
  [[ -f "$2" && "$(plutil -convert xml1 -o - "$1")" == "$(plutil -convert xml1 -o - "$2")" ]]
}

install_jobs() {
  local i name
  [[ -f "$SVC/.ticket/server-clients.yaml" ]] || fail "$SVC is not a service HOME: it has no .ticket/server-clients.yaml"
  no_update
  if [[ ! -e "$bin" ]]; then
    [[ -x "$TK" ]] || fail "no tk at $TK"
    mkdir -p "$SVC/bin"
    install -m 755 "$TK" "$bin"
  fi
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  render com.enderrealm.tk-server.plist "$tmp/server.plist"
  render com.enderrealm.tk-server-watchdog.plist "$tmp/watchdog.plist"
  render com.enderrealm.tk-server-updater.plist "$tmp/updater.plist"
  mkdir -p "$agents"

  if loaded "$LABEL" && same "$tmp/server.plist" "$agents/$LABEL.plist"; then
    echo "$LABEL is loaded from this definition: not restarted"
    launchctl kickstart "$domain/$LABEL"
  else
    if loaded "$LABEL"; then
      echo "$LABEL is loaded from a definition that differs: replacing and restarting it"
      unload "$LABEL" || fail "$why"
    fi
    healthy && fail "another process already answers on $LISTEN; stop it first"
    install -m 644 "$tmp/server.plist" "$agents/$LABEL.plist"
    load "$LABEL" || fail "$why"
  fi

  unload "$UPDATER" || fail "$why"
  unload "$WATCHDOG" || fail "$why"
  for name in $scripts; do
    install -m 755 "$here/$name" "$SVC/$name"
  done
  install -m 644 "$tmp/watchdog.plist" "$agents/$WATCHDOG.plist"
  load "$WATCHDOG" || fail "$why"
  install -m 644 "$tmp/updater.plist" "$agents/$UPDATER.plist"
  # The updater's first run takes the lock.
  exec 9>&-
  load "$UPDATER" || fail "$why"

  for ((i = 0; i < 60; i++)); do
    if healthy; then
      echo "$LABEL answers on $LISTEN; $WATCHDOG logs to $SVC/watchdog.log, $UPDATER to $updater_log"
      return
    fi
    sleep 1
  done
  fail "$LABEL, $WATCHDOG and $UPDATER are loaded, but nothing answers on $LISTEN; see $SVC/server.log"
}

# The updater and the watchdog go first, so that nothing acts on the server
# while it stops.
uninstall_jobs() {
  local name
  [[ ! -d "$SVC" ]] || no_update
  for name in "$UPDATER" "$WATCHDOG" "$LABEL"; do
    unload "$name" || fail "$why"
    rm -f "$agents/$name.plist"
  done
  for name in $scripts; do
    rm -f "$SVC/$name"
  done
  echo "$LABEL, $WATCHDOG and $UPDATER are removed"
}

# An update that is already running is waited for, so that when this succeeds
# nothing changes the server any more.
pause_updates() {
  touch "$paused"
  lock 30 || fail "updates are paused, but one was already running and will finish; $updater_log says when"
  log "updates are paused"
}

resume_updates() {
  rm -f "$paused"
  log "updates are resumed"
}

case "${1:-}" in
  install) install_jobs ;;
  uninstall) uninstall_jobs ;;
  pause) pause_updates ;;
  resume) resume_updates ;;
  *) echo "usage: $0 install|uninstall|pause|resume" >&2; exit 2 ;;
esac
