#!/bin/bash
# Installs or removes the launchd jobs that run `tk server` on this machine:
# the server, and the watchdog that starts it when launchd does not. Both can
# be repeated. docs/rollout-hosted-tk.md has the service HOME they need, and
# how to stop and start the server.
#
#   deploy/launchd/tk-server-job.sh install
#   deploy/launchd/tk-server-job.sh uninstall
#
# install leaves a server alone that is loaded from an equivalent definition.
# One whose definition differs is replaced, which restarts it. The watchdog is
# always replaced. uninstall leaves the service HOME as it is, but for the
# watchdog's script.
#
# SVC, LISTEN, TK and LABEL override the service HOME, the address, the tk
# binary and the server's label.

set -euo pipefail

SVC="${SVC:-$HOME/.tk-service}"
LISTEN="${LISTEN:-127.0.0.1:7600}"
TK="${TK:-/opt/homebrew/bin/tk}"
LABEL="${LABEL:-com.enderrealm.tk-server}"
WATCHDOG="$LABEL-watchdog"

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
agents="$HOME/Library/LaunchAgents"
domain="gui/$(id -u)"

fail() {
  echo "tk-server-job: $1" >&2
  exit 1
}

loaded() {
  launchctl print "$domain/$1" >/dev/null 2>&1
}

healthy() {
  curl -fsS -m 5 "http://$LISTEN/healthz" >/dev/null 2>&1
}

render() {
  sed -e "s|@LABEL@|$LABEL|g" -e "s|@SVC@|$SVC|g" -e "s|@LISTEN@|$LISTEN|g" -e "s|@TK@|$TK|g" "$here/$1" >"$2"
  plutil -lint -s "$2" || fail "$1 does not render to a valid plist"
}

# same compares what two plists say, whatever their layout.
same() {
  [[ -f "$2" && "$(plutil -convert xml1 -o - "$1")" == "$(plutil -convert xml1 -o - "$2")" ]]
}

# unload waits for the job to be gone, which bootout does not always do: until
# then its process may still run, and a bootstrap fails.
unload() {
  local out="" i
  loaded "$1" || return 0
  out=$(launchctl bootout "$domain/$1" 2>&1) || true
  for ((i = 0; i < 100; i++)); do
    loaded "$1" || return 0
    sleep 0.2
  done
  fail "$1 is still loaded after launchctl bootout: $out"
}

# load starts the job too: launchd may defer the start that loading asks for.
# On a job that is already running, kickstart does nothing.
load() {
  local out i
  for ((i = 1; ; i++)); do
    out=$(launchctl bootstrap "$domain" "$agents/$1.plist" 2>&1) && break
    # launchctl fails this way in passing, most often just after a bootout.
    [[ $i -lt 5 && "$out" == *"Input/output error"* ]] || fail "launchctl bootstrap $1: $out"
    sleep "$i"
  done
  launchctl kickstart "$domain/$1"
}

install_jobs() {
  local i
  [[ -x "$TK" ]] || fail "no tk at $TK"
  [[ -f "$SVC/.ticket/server-clients.yaml" ]] || fail "$SVC is not a service HOME: it has no .ticket/server-clients.yaml"
  tmp=$(mktemp -d)
  trap 'rm -rf "$tmp"' EXIT
  render com.enderrealm.tk-server.plist "$tmp/server.plist"
  render com.enderrealm.tk-server-watchdog.plist "$tmp/watchdog.plist"
  mkdir -p "$agents"

  if loaded "$LABEL" && same "$tmp/server.plist" "$agents/$LABEL.plist"; then
    echo "$LABEL is loaded from this definition: not restarted"
    launchctl kickstart "$domain/$LABEL"
  else
    if loaded "$LABEL"; then
      echo "$LABEL is loaded from a definition that differs: replacing and restarting it"
      unload "$LABEL"
    fi
    healthy && fail "another process already answers on $LISTEN; stop it first"
    install -m 644 "$tmp/server.plist" "$agents/$LABEL.plist"
    load "$LABEL"
  fi

  unload "$WATCHDOG"
  install -m 755 "$here/tk-server-watchdog.sh" "$SVC/tk-server-watchdog.sh"
  install -m 644 "$tmp/watchdog.plist" "$agents/$WATCHDOG.plist"
  load "$WATCHDOG"

  for ((i = 0; i < 60; i++)); do
    if healthy; then
      echo "$LABEL answers on $LISTEN; $WATCHDOG logs to $SVC/watchdog.log"
      return
    fi
    sleep 1
  done
  fail "$LABEL and $WATCHDOG are loaded, but nothing answers on $LISTEN; see $SVC/server.log"
}

# The watchdog goes first, so that nothing acts on the server while it stops.
uninstall_jobs() {
  unload "$WATCHDOG"
  rm -f "$agents/$WATCHDOG.plist" "$SVC/tk-server-watchdog.sh"
  unload "$LABEL"
  rm -f "$agents/$LABEL.plist"
  echo "$LABEL and $WATCHDOG are removed"
}

case "${1:-}" in
  install) install_jobs ;;
  uninstall) uninstall_jobs ;;
  *) echo "usage: $0 install|uninstall" >&2; exit 2 ;;
esac
