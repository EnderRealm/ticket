#!/usr/bin/env bash
# The gate before `tk server` takes over a central store. It reports every edit
# that has not reached the store's Git remote and every process that can still
# write the store, and changes nothing: exit 0 when there is none, 1 when there
# is any, 2 on bad usage. docs/rollout-hosted-tk.md says what to do about each.
#
#   scripts/hosted-cutover-check.sh <store> [<other clone of the store>...]
#
# Writers are found in the process list and not by the maintenance lock: tk
# 8.15.0 and earlier sync and journal without taking it, so a free lock does
# not show that nobody writes. Loom is left out: through v1.15.0 it only reads
# the store, and files tickets from `loom ui` by running tk.

set -uo pipefail

[[ $# -ge 1 ]] || { echo "usage: $0 <store> [<other clone of the store>...]" >&2; exit 2; }
for dir in "$@"; do
  git -C "$dir" rev-parse --git-dir >/dev/null 2>&1 || { echo "$dir is not a git repository" >&2; exit 2; }
done

# git status would otherwise refresh the index of a repository a writer may
# still be using.
export GIT_OPTIONAL_LOCKS=0 LC_ALL=C

blockers=0
blocked() {
  echo "BLOCKED: $1"
  blockers=$((blockers + 1))
}

store=$1

# The remote is asked directly rather than through a fetch, which would write.
branch=$(git -C "$store" symbolic-ref --quiet --short HEAD)
remote=$(git -C "$store" config "branch.$branch.remote")
ref=$(git -C "$store" config "branch.$branch.merge")
tip=""
if [[ -z "$remote" || -z "$ref" ]]; then
  blocked "$store: its branch tracks no remote, so nothing shows its commits were pushed"
elif ! tip=$(git -C "$store" ls-remote --exit-code "$remote" "$ref" | cut -f1) || [[ -z "$tip" ]]; then
  blocked "$store: cannot read $ref from $remote"
elif [[ "$(git -C "$store" rev-parse HEAD)" != "$tip" ]]; then
  blocked "$store: HEAD is not the remote's $ref: commits are unpushed or not yet pulled"
fi

for repo in "$@"; do
  gitdir=$(git -C "$repo" rev-parse --absolute-git-dir)
  for state in rebase-merge rebase-apply MERGE_HEAD CHERRY_PICK_HEAD REVERT_HEAD sequencer; do
    [[ -e "$gitdir/$state" ]] && blocked "$repo: a git operation is unfinished ($state)"
  done
  [[ -e "$repo/.tk-sync-blocked" ]] && blocked "$repo: sync is blocked: $(head -c 160 "$repo/.tk-sync-blocked" | head -1)"

  # The paths tk sync commits, and no others: a store can hold untracked files
  # of its owner's. A new ticket is untracked, and status.showUntrackedFiles
  # could hide it.
  edits=$(git -C "$repo" status --porcelain --untracked-files=all -- tickets config.yaml catalog.yaml) || blocked "$repo: git status failed"
  [[ -n "$edits" ]] && blocked "$repo: $(wc -l <<<"$edits" | tr -d ' ') uncommitted path(s): $(head -3 <<<"$edits" | tr '\n' ' ')"

  # A sync whose autostash did not apply leaves the edits in the stash.
  stashes=$(git -C "$repo" stash list | wc -l | tr -d ' ')
  [[ "$stashes" -gt 0 ]] && blocked "$repo: $stashes stash(es) may hold edits"

  # Containment is judged in the store: a clone may lack the remote's newest
  # commits, but a commit the store has never seen is one nobody pulled. A
  # store that lacks the tip itself is blocked above.
  git -C "$store" cat-file -e "$tip^{commit}" 2>/dev/null && while read -r sha name; do
    git -C "$store" merge-base --is-ancestor "$sha" "$tip" 2>/dev/null ||
      blocked "$repo: $name has commits the remote's $ref does not"
  done < <(
    git -C "$repo" for-each-ref --format='%(objectname) %(refname:short)' refs/heads
    git -C "$repo" symbolic-ref --quiet HEAD >/dev/null || echo "$(git -C "$repo" rev-parse HEAD) detached HEAD"
  )
done

# Every user's processes, since a hosted agent runs under its own. lstart is
# five fields, so the command starts at the eighth. A short-lived tk command
# is reported too; run the check again.
processes=$(ps -axww -o pid= -o user= -o lstart= -o command=) || blocked "cannot list processes"
while read -r pid user day month date time year exe args; do
  case "${exe##*/}" in
    tk | shuttle | weft-worker)
      blocked "pid $pid ($user, started $month $date $time $year) can write the store: ${exe##*/} ${args:0:60}" ;;
  esac
done <<<"$processes"

if [[ $blockers -gt 0 ]]; then
  echo "$blockers blocker(s): do not transfer ownership"
  exit 1
fi
echo "clear: $store is at $tip on $remote, and no tk, shuttle or weft-worker process is running"
