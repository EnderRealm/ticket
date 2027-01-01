#!/bin/bash
# Installs the latest tk release as the tk server's binary, $SVC/bin/tk, and
# puts the previous one back when the new one does not come up. One run is one
# check; launchd starts one every five minutes, and one can be started by hand.
# It changes no other tk on the machine: Homebrew's is the CLI's.
#
# A run logs to $SVC/updater.log, and logs nothing when nothing has changed.
# A release that is not what its tag says, or that did not come up, is a line of
# $SVC/updater-failed and is not tried again; any other refusal is retried. The binary an update replaced stays beside the new one as
# tk.previous.
#
# Beside the overrides in tk-server-launchd.sh, RELEASES is the page releases
# are read from, CONFIRM the seconds a server has to answer, and POLL the
# seconds between looks.

set -uo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=tk-server-launchd.sh
source "$here/tk-server-launchd.sh"

RELEASES="${RELEASES:-https://github.com/EnderRealm/ticket/releases}"
CONFIRM="${CONFIRM:-120}"
POLL="${POLL:-2}"

failed="$SVC/updater-failed"
# On the binary's own filesystem, so that installing is a rename.
staging="$SVC/bin/.updating"

# log_once logs what the next runs would repeat: nothing, if it is already the
# last line of the log.
log_once() {
  [[ "$(tail -n 1 "$updater_log" 2>/dev/null | cut -d ' ' -f 2-)" == "$1" ]] || log "$1"
}

# refuse ends a run that has not touched the server.
refuse() {
  log_once "$1"
  exit 1
}

version_of() {
  "$1" --version 2>/dev/null | sed -n 's/^tk version //p'
}

# newer holds when version $1 is later than $2. A $2 that is no release's is a
# local build, which every release is later than.
newer() {
  local IFS=. i a b
  [[ "$2" =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || return 0
  # shellcheck disable=SC2206
  a=($1) b=($2)
  for i in 0 1 2; do
    ((10#${a[i]} == 10#${b[i]})) || break
  done
  ((10#${a[i]} > 10#${b[i]}))
}

# fetch downloads $1 to $2. Its reason leaves out how long curl waited, which
# would make each repeat of one failure a new line in the log.
fetch() {
  local out
  out=$(curl -fsSL --connect-timeout 10 -m 300 -o "$2" "$1" 2>&1) && return 0
  why="download $1: ${out%% after *}"
  return 1
}

# answering prints the version the server reports, which is empty from a tk
# released before it reported one, and fails when nothing answers.
answering() {
  curl -fsS -m 5 -o /dev/null -w '%header{tk-version}' "http://$LISTEN/healthz" 2>/dev/null
}

# confirm waits for the server to report version $1. With $2 set, an answer with
# no version will do.
confirm() {
  local began=$SECONDS got
  while true; do
    if got=$(answering); then
      [[ "$got" == "$1" || (-z "$got" && -n "${2:-}") ]] && return 0
      why="the server reports version ${got:-none}, not $1"
    else
      why="nothing answers on $LISTEN"
      # launchd may not restart a server that exited, and the watchdog is
      # holding off.
      launchctl kickstart "$domain/$LABEL" >/dev/null 2>&1
    fi
    ((SECONDS - began < CONFIRM)) || return 1
    sleep "$POLL"
  done
}

# run_server replaces the server's binary with the file $1 and confirms what
# then runs, as confirm does with the rest. The server is gone before its binary
# changes: its stop lets the requests in flight finish.
run_server() {
  unload "$LABEL" || return
  if ! mv -f "$1" "$bin"; then
    why="could not install $1 as $bin"
    return 1
  fi
  load "$LABEL" || return
  confirm "${@:2}"
}

# restore puts the previous binary back. The update has then ended, whatever
# came of it, so the watchdog has the server again.
restore() {
  local previous ok=""
  previous=$(version_of "$bin.previous")
  if cp -p "$bin.previous" "$staging/tk"; then
    run_server "$staging/tk" "$previous" older && ok=1
  else
    why="could not copy $bin.previous"
  fi
  rm -f "$updating"
  if [[ -z "$ok" ]]; then
    log "the tk server is down and needs a person: tk $previous did not come back either: $why. See $SVC/server.log; the binaries are $bin and $bin.previous, and the job is $agents/$LABEL.plist"
    return 1
  fi
  log "tk $previous is back and answers"
}

# recover ends an update whose run died: the server was stopped, or is on a
# binary nobody confirmed.
recover() {
  local tag
  tag=$(cat "$updating")
  touch "$updating"
  if [[ -n "$tag" && "$(answering)" == "${tag#v}" ]]; then
    rm -f "$updating"
    log "installed ${tag#v}: its update was interrupted, and the server answers and reports it"
    return 0
  fi
  log "the update to ${tag:-a release} was interrupted: putting the previous binary back"
  restore
}

lock 0 || exit 0
trap 'rm -rf "$staging"' EXIT
rm -rf "$staging"
mkdir -p "$staging" || refuse "could not create $staging"
if [[ -e "$updating" ]]; then
  recover || exit 1
fi
[[ -e "$paused" ]] && exit 0

if ! out=$(curl -sS --connect-timeout 10 -m 30 -o /dev/null -w '%{http_code} %{redirect_url}' "$RELEASES/latest" 2>&1); then
  out=${out%% after *}
  refuse "could not read the latest release: ${out%%$'\n'*}"
fi
tag="${out##*/tag/}"
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || refuse "no vX.Y.Z release at $RELEASES/latest, which answered $out"
version="${tag#v}"
current=$(version_of "$bin")
newer "$version" "$current" || exit 0
grep -qxF "$tag" "$failed" 2>/dev/null && exit 0
loaded "$LABEL" || refuse "$tag is not installed: $LABEL is not loaded, so the server was stopped on purpose"

case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  *) arch=$(uname -m) ;;
esac
archive="ticket_${version}_darwin_$arch.tar.gz"
fetch "$RELEASES/download/$tag/checksums.txt" "$staging/checksums.txt" || refuse "$tag is not installed: $why"
fetch "$RELEASES/download/$tag/$archive" "$staging/$archive" || refuse "$tag is not installed: $why"
want=$(awk -v name="$archive" '$2 == name { print $1 }' "$staging/checksums.txt")
got=$(shasum -a 256 "$staging/$archive" | cut -d ' ' -f 1)
[[ -n "$want" && "$got" == "$want" ]] || refuse "$tag is not installed: the sha256 of $archive is $got, and checksums.txt has ${want:-no line for it}"

out=$(tar -xzf "$staging/$archive" -C "$staging" tk 2>&1) || refuse "$tag is not installed: could not extract tk from $archive: $out"
got=$(version_of "$staging/tk")
if [[ "$got" != "$version" ]]; then
  # The same archive would say the same again.
  echo "$tag" >>"$failed"
  refuse "$tag is not installed and will not be tried again: its tk reports version ${got:-none}"
fi

# Copied aside first, so that tk.previous is never half written.
{ cp -p "$bin" "$staging/previous" && mv -f "$staging/previous" "$bin.previous"; } || refuse "$tag is not installed: could not keep $bin as $bin.previous"
[[ -e "$paused" ]] && exit 0
echo "$tag" >"$updating" || refuse "$tag is not installed: could not write $updating"
log "updating tk ${current:-(unknown)} to $version: stopping the server"
if run_server "$staging/tk" "$version"; then
  rm -f "$updating"
  log "installed $version: the server answers and reports it"
else
  echo "$tag" >>"$failed"
  log "$tag did not come up and will not be tried again: $why. Putting tk ${current:-(unknown)} back"
  restore
fi
