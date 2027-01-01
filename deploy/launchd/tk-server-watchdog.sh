#!/bin/bash
# Starts the tk server's launchd job when it is loaded and has no process.
# launchd can leave a KeepAlive job stopped (`pended nondemand spawn`); a
# kickstart is demand, which it does not defer.
#
#   tk-server-watchdog.sh <label> <update marker>
#
# A job that is not loaded was booted out on purpose and is left alone: nothing
# here bootstraps. kickstart runs without -k, so it does nothing to a job that
# has a process, and fails on one booted out since the last look.
#
# While the update marker exists the updater is stopping and starting the server
# itself, and the job is left alone. An updater that died leaves the marker
# behind, so one older than any update takes, 15 minutes, no longer counts.
#
# POLL and GRACE are seconds. launchd restarts a job no sooner than 10 seconds
# after its last start, so GRACE has to be longer than that.

set -uo pipefail

[[ $# -eq 2 ]] || { echo "usage: $0 <label> <update marker>" >&2; exit 2; }
target="gui/$(id -u)/$1"
marker=$2
poll=${POLL:-5}
grace=${GRACE:-15}

log() {
  echo "$(date +%Y-%m-%dT%H:%M:%S%z) $1"
}

# field prints one of the job's own fields. Those are indented by one tab; the
# blocks nested in the job repeat some of their names further in.
field() {
  printf '%s\n' "$job" | sed -n $'s/^\t'"$1 = //p"
}

updating() {
  [[ -e "$marker" && -n "$(find "$marker" -mmin -15 2>/dev/null)" ]]
}

log "watching $target"
since=""
runs=""
while true; do
  if ! job=$(launchctl print "$target" 2>/dev/null) || updating || [[ -n "$(field pid)" ]]; then
    since=""
  elif [[ -z "$since" || "$(field runs)" != "$runs" ]]; then
    # Newly without a process, or launchd has started it again since the last
    # look and it exited.
    since=$SECONDS
    runs=$(field runs)
  elif ((SECONDS - since >= grace)); then
    found=""
    for name in state runs "last exit code" "last terminating signal" "pended nondemand spawn"; do
      value=$(field "$name")
      [[ -n "$value" ]] && found="$found, $name = $value"
    done
    log "kickstarting $target: no process for $((SECONDS - since))s${found}"
    out=$(launchctl kickstart "$target" 2>&1) || log "kickstart failed: $out"
    since=""
  fi
  sleep "$poll"
done
