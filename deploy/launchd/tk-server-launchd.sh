# Sourced by tk-server-job.sh and tk-server-updater.sh: where the service's
# files are, and how its jobs are stopped and started. A function that fails
# returns non-zero and leaves the reason in $why.
#
# SVC, LISTEN and LABEL override the service HOME, the address and the server's
# label.

SVC="${SVC:-$HOME/.tk-service}"
LISTEN="${LISTEN:-127.0.0.1:7600}"
LABEL="${LABEL:-com.enderrealm.tk-server}"

agents="$HOME/Library/LaunchAgents"
domain="gui/$(id -u)"
why=""

bin="$SVC/bin/tk"
updater_log="$SVC/updater.log"
# Exists while updates are paused.
paused="$SVC/updater-paused"
# Names the release being installed, from before the server is stopped until the
# update has ended. The watchdog holds off while it is fresh.
updating="$SVC/updater-updating"

# lock takes the lock an update runs under, waiting up to $1 seconds. It is held
# on descriptor 9 until the script exits or closes that.
lock() {
  exec 9>>"$SVC/updater.lock"
  /usr/bin/lockf -s -t "$1" 9
}

log() {
  echo "$(date +%Y-%m-%dT%H:%M:%S%z) $1" | tee -a "$updater_log"
}

loaded() {
  launchctl print "$domain/$1" >/dev/null 2>&1
}

# unload waits for the job to be gone, which bootout does not always do: until
# then its process may still run, and a bootstrap fails. The wait outlasts the
# server's ExitTimeOut.
unload() {
  local out="" i
  loaded "$1" || return 0
  out=$(launchctl bootout "$domain/$1" 2>&1) || true
  for ((i = 0; i < 225; i++)); do
    loaded "$1" || return 0
    sleep 0.2
  done
  why="$1 is still loaded after launchctl bootout: $out"
  return 1
}

# load starts the job too: launchd may defer the start that loading asks for.
# On a job that is already running, kickstart does nothing. It runs without -k,
# which launchd answers by refusing to start a binary signed differently from
# the one the job was loaded with.
load() {
  local out i
  for ((i = 1; ; i++)); do
    out=$(launchctl bootstrap "$domain" "$agents/$1.plist" 2>&1) && break
    # launchctl fails this way in passing, most often just after a bootout.
    if [[ $i -ge 5 || "$out" != *"Input/output error"* ]]; then
      why="launchctl bootstrap $1: $out"
      return 1
    fi
    sleep "$i"
  done
  out=$(launchctl kickstart "$domain/$1" 2>&1) && return 0
  why="launchctl kickstart $1: $out"
  return 1
}
