# Rollout: tickets hosted by `tk server`

Runbook for moving one central store from many `tk` processes to one `tk server`, and for recovering when a check fails. It was rehearsed on 2026-12-25 on isolated copies of the store; the results are under [Rehearsal record](#rehearsal-record). The live switch is a separate, operator-run step (`ticket/activate-hosted-tk-7eda`).

**Rollback owner: the operator, Steve.** He alone decides to go past the [stop point](#the-stop-point), or to go back after it.

In scope: the store on Studio, every client of it, and every other clone of it. Out of scope: giving cloud sessions a route to Studio. The switch does not wait for one; until it exists, cloud sessions have no tickets (see [Cloud sessions](#cloud-sessions)).

## What the switch changes

| | Before | After |
|---|---|---|
| Who writes the store | every `tk` command, `tk serve`, shuttle and the watcher | one `tk server`, for all of them |
| Who syncs and journals | the watcher and every `tk serve` | the same `tk server` |
| Config | `central_root` | `server` added on each machine; `central_root` may stay and is not read |
| Store, its history, the journal | `central_root`, `~/.ticket/state` | the same files, in place |

No ticket is rewritten, imported or converted. The store's Git history continues from its last commit.

### Facts the procedure depends on

Each was observed in the rehearsal.

- **The maintenance lock does not see old writers.** tk 8.15.0 and earlier sync and journal without taking `~/.ticket/state/maintenance.lock`. A `tk server` started beside an 8.15.0 watcher reported `maintenance.owner: true` for nine cycles while that watcher kept cycling. `owner: true` proves single ownership only together with an empty list of old processes.
- **8.15.0 ignores `server`.** On a switched machine its `tk watch run` starts, reads the old `central_root` and journals; it has to be absent, not merely configured. Its `tk init` rewrites the config and drops the `server` line, which puts that machine back on its local store.
- **`tk server` needs a HOME of its own.** It refuses to start on a config that names a `server`. One already running when `server` is added to its config keeps answering and still reports `owner: true`, but stops syncing with no error. The service HOME below shares the operator's journal, locks and Git identity, and nothing else.
- **Do not start `tk server` inside a Git checkout.** A project with no path on this machine is journalled from the process's working directory.
- **`tk watch stop` is refused once `server` is set.** Stop the watcher first.
- **Stopping `tk server` during a fetch leaves a `.tk-sync-blocked` marker.** The next sync clears it.

## Prerequisites

Do not start the ownership transfer until each is true.

- [ ] A tk release with hosted mode is installed on every machine and for every user that runs tk. 8.15.0, the newest release on 2026-12-25, has none: `tk serve --help` mentions hosted mode only in a release that has it.
- [ ] loom, shuttle, NextBoard and warp are installed at a version with hosted mode (the commits under [Client checks](#client-checks), or later).
- [ ] `https://tk.enderrealm.com` reaches `127.0.0.1:7600` on Studio, by the steps in the ingress repository's README. That README shows the start command without a separate HOME; use the one here.
- [ ] Shuttle's missing hosted writes are finished (`shuttle/ae00`, `shuttle/a1e1`), or their loss is accepted. Shuttle at 6b9cb03 refuses ticket edits, marks, tests, intake, grooming and ticket-scoped observer actions on a hosted machine.
- [ ] The people who own other clones have listed them. Nothing in the store names them.

## Inventory

Taken read-only on Studio on 2026-12-25. Refresh it on the day, on every machine:

```bash
tk --version
ps -axww -o pid= -o user= -o lstart= -o command= | grep -E '[/ ]tk (serve|server|watch)( |$)'
go version -m "$(command -v loom)" | grep EnderRealm/ticket
go version -m "$(command -v shuttle)" | grep EnderRealm/ticket
launchctl list | grep -E 'loom|shuttle|nextboard|weft'
crontab -l
grep -c 'path:' ~/.ticket/config.yaml
grep -cE '^server:' ~/.ticket/config.yaml
```

The binary a running process was started from, which can be older than the installed one:

```bash
lsof -a -d txt -p <pid> -Fn | sed -n 's/^n//p' | head -1
```

| Item | 2026-12-25 |
|---|---|
| Installed tk | 8.15.0 |
| `tk watch run` | one, started 2026-11-27, still running the 8.14.0 binary |
| `tk serve` | about 20, the oldest started 2026-11-27 |
| loom | receiver, shipper, summarizer, extractor, updater; embeds ticket v8.13.0 |
| shuttle | daemon, watchdog, updater; embeds ticket v8.14.1-0.20261127035509 |
| NextBoard | server, updater |
| weft | release builder; `weft-worker` runs under shuttle |
| Hosted mode | not configured: no `server`, no token file |
| Second clones on Studio | none found under `~/code` |
| Scheduled tk outside these | none in the LaunchAgents or the crontab |

The destination is one `tk server` on Studio, on `127.0.0.1:7600`, holding the existing store, reached by every client at `https://tk.enderrealm.com`.

## Stages

These are three separate decisions. Finishing one does not start the next.

1. **Code delivery.** Releases are installed. No client changes behaviour until its machine's config names a `server`.
2. **Service startup.** `tk server` runs on a copy of the store. Nothing uses it.
3. **Ownership transfer.** The service takes the real store, and clients are switched.

The commands use these names. Export them in every terminal and on every machine where you run a block below; a block that writes or decides anything stops if a name it needs is unset. The gate is run from a checkout of this repository.

```bash
export STORE="$HOME/code/tickets-store"
export SVC="$HOME/.tk-service"
export LISTEN=127.0.0.1:7600
export URL=https://tk.enderrealm.com
export EVIDENCE="$HOME/hosted-tk-evidence"
export STAGE="$EVIDENCE/stage"
```

## Stage 1: code delivery

1. Release tk, as in the README's "Releasing". *Not rehearsed: the rehearsal used binaries built from the commits named below.*
2. Install it on every machine and for every user (`brew upgrade ticket`). *Not rehearsed.* loom, shuttle and NextBoard install their own releases.
3. Run the inventory again. Every tk is at the new version. Old `tk serve` processes keep the old code until their sessions end; that is expected here and dealt with in stage 3.

**Go back:** reinstall the previous release. Nothing else has changed.

## Stage 2: service startup

Build the service's HOME. `state` and `Library/Caches/tk` are links so that the service, and any `tk` still run by the operator, use one journal, one maintenance lock and one store lock.

```bash
mkdir -p "${EVIDENCE:?}" "${SVC:?}/.ticket" "$SVC/Library/Caches" "$HOME/.ticket/state" "$HOME/Library/Caches/tk" &&
  cp "$HOME/.ticket/config.yaml" "$SVC/.ticket/config.yaml" &&
  ln -sfn "$HOME/.ticket/state" "$SVC/.ticket/state" &&
  ln -sfn "$HOME/Library/Caches/tk" "$SVC/Library/Caches/tk" &&
  ln -sfn "$HOME/.gitconfig" "$SVC/.gitconfig"
```

Create a token for Studio's own clients and the clients file. Add one entry per further machine, each with its own token and without `owner`.

```bash
(
  umask 077
  TOKEN=$(openssl rand -hex 32) &&
    printf 'clients:\n  - name: studio\n    owner: true\n    token_sha256: %s\n' "$(printf %s "$TOKEN" | shasum -a 256 | cut -d' ' -f1)" > "${SVC:?}/.ticket/server-clients.yaml" &&
    printf %s "$TOKEN" > "$HOME/.ticket/server-token"
)
```

Run the service on a copy. `TK_STORE_ROOT` turns sync and the journal off, so it can push nothing and land nothing.

```bash
git clone -q "${STORE:?}" "${STAGE:?}" && {
  (cd "${SVC:?}" && HOME="$SVC" TK_STORE_ROOT="$STAGE" exec tk server --listen "$LISTEN" --clients "$SVC/.ticket/server-clients.yaml") > "${EVIDENCE:?}/stage.log" 2>&1 &
  echo $! > "$EVIDENCE/stage.pid"
}
```

From each machine, with its token in `~/.ticket/server-token`:

```bash
printf 'Authorization: Bearer %s\n' "$(cat "$HOME/.ticket/server-token")" | curl -sS -H @- "$URL/api/status" | jq '{complete, caller, maintenance}'
```

`complete` is `true`, and `caller` is the name this machine should have. Then try a client without switching the machine, through a HOME that names the service:

```bash
mkdir -p "${EVIDENCE:?}/trial/.ticket" &&
  printf 'server: %s\n' "${URL:?}" > "$EVIDENCE/trial/.ticket/config.yaml" &&
  install -m 600 "$HOME/.ticket/server-token" "$EVIDENCE/trial/.ticket/server-token" &&
  (cd "$EVIDENCE" && HOME="$EVIDENCE/trial" tk query --all-projects) | wc -l
```

The count is the number of tickets in the copy. Stop the staged service and discard the copy:

```bash
kill "$(cat "$EVIDENCE/stage.pid")" &&
  rm -rf "${STAGE:?}" "${EVIDENCE:?}/trial"
```

Stage 3 runs the same command without `TK_STORE_ROOT`, from the launchd jobs in [`deploy/launchd`](../deploy/launchd). Do not install them yet: installing also starts them. Their server job points `--shuttle-url` at Shuttle on Studio and `--loom-bin` at `$SVC/bin/loom`, a wrapper that runs loom under the operator's HOME. The server does not start without that wrapper.

**Go back:** stop the staged service. The real store was only read.

## Stage 3: ownership transfer

### 1. Settle outstanding work

- **Agent sessions.** End every session that has a `tk serve`, on every machine. A session cannot be moved: its `tk serve` keeps the old code and the old store for as long as it lives. Finish or park running `/work` runs first.
- **Shuttle and weft.** Let runs finish, then stop shuttle's daemon, watchdog and updater, so nothing starts another. *Not rehearsed: it needs shuttle's own jobs.*
- **Loom.** Close `loom ui`. Loom (read at v1.15.0) only reads the store itself; filing a ticket candidate from `loom ui` runs the `tk` command, which the gate would see only while it runs. Loom's daemons can stay up.
- **Claims.** A live claim is ticket data and moves with the store. Release now any claim whose session has ended; after the switch `tk release` does it through the service.
- **Second clones.** In each, run `tk sync`. If it reports `sync blocked`, resolve it as in [An edit conflicts](#an-edit-conflicts). Leave the clone in place afterwards.
- **Cloud sessions.** Commit warp's `TICKET_ACCESS=hosted` (`scripts/cloud-session.sh`), then end every running cloud session. One started earlier holds its own clone and can push to the store's remote. Check that each has pushed, since its clone goes with it.
- **The watcher.** Stop it with the version that started it, or a newer one, while `server` is still unset:

```bash
tk watch stop
tk sync
```

### 2. Pass the gate

```bash
scripts/hosted-cutover-check.sh "${STORE:?}"
```

Name each other clone on the machine as a further argument, and run the script on every other machine that has a clone, with that clone as `<store>`. It only reads. It exits 0 with `clear:` and the revision, or 1 with one `BLOCKED:` line per reason.

**Stop on any `BLOCKED` line.** Never delete a lock, a marker or an edit to get past one.

| `BLOCKED` line | What to do |
|---|---|
| `N uncommitted path(s)` | `tk sync` in that store |
| `HEAD is not the remote's` | `tk sync`; a commit is not pushed, or not pulled |
| `sync is blocked` | `tk sync` once. If it says so again, see [An edit conflicts](#an-edit-conflicts) |
| `a git operation is unfinished` | finish it by hand, then `tk sync` |
| `stash(es) may hold edits` | read each stash; apply it and sync, or drop it once its content is known to be in the store |
| `<branch> has commits the remote's … does not` | an unpushed branch: push its edits through `tk sync`, or enter them again |
| `pid … can write the store` | end the session or job that owns it; do not kill it by name |
| `cannot read … from …` | the remote is unreachable, so nothing shows that edits were shared. Stop until it is back |

Run it again one minute later. A revision that moved between the two runs means something still writes, possibly on another machine or in a cloud session: find it before going on.

### 3. Record the state

```bash
git -C "${STORE:?}" rev-parse HEAD > "${EVIDENCE:?}/head" &&
  git -C "$STORE" bundle create "$EVIDENCE/tickets-store.bundle" --all &&
  git -C "$STORE" bundle verify "$EVIDENCE/tickets-store.bundle" &&
  rm -rf "$EVIDENCE/state" &&
  cp -R "$HOME/.ticket/state" "$EVIDENCE/state" &&
  cp "$HOME/.ticket/config.yaml" "$EVIDENCE/config.yaml" &&
  tk query --all-projects > "$EVIDENCE/before.jsonl"
```

The bundle's HEAD is the last revision both arrangements agree on.

### 4. Start the service on the store

With `SVC` and `LISTEN` exported, from a checkout of this repository:

```bash
deploy/launchd/tk-server-job.sh install
```

It copies `/opt/homebrew/bin/tk` to `$SVC/bin/tk`, unless the service already has a binary there, writes three jobs to `~/Library/LaunchAgents`, starts them, and returns once `/healthz` answers:

- `com.enderrealm.tk-server` runs the server, from `$SVC/bin/tk`, and logs to `$SVC/server.log`.
- `com.enderrealm.tk-server-watchdog` starts the server when its job is loaded and has had no process for 15 seconds. launchd is asked to keep the server alive, but macOS can defer that without limit (`pended nondemand spawn` in `launchctl print`). Each recovery is a line in `$SVC/watchdog.log`, with the time and the state launchd was in. The watchdog never loads a job, and leaves the server alone while an update is running.
- `com.enderrealm.tk-server-updater` checks for a tk release every five minutes and installs it as `$SVC/bin/tk`, which restarts the server, or puts the previous binary back. It logs to `$SVC/updater.log`. [Releases on the live server](../README.md#releases-on-the-live-server) has how to pause it and how to go back a release. It changes no other tk on the machine.

It can be run again. A server loaded from the same definition is not restarted; if the definition differs, it says so, replaces the job and restarts the server. It never replaces `$SVC/bin/tk`, and refuses to run beside an update.

*The rehearsal of 2026-12-25 ran the server's command directly. The jobs were rehearsed on 2026-12-28; see [The launchd jobs](#the-launchd-jobs).*

After about 15 seconds:

```bash
printf 'Authorization: Bearer %s\n' "$(cat "$HOME/.ticket/server-token")" | curl -sS -H @- "$URL/api/status" | jq '{complete, maintenance: (.maintenance | {owner, holder_pid, cycles, sync}), journal_errors: [.maintenance.journal.projects | to_entries[] | select(.value.error) | .key]}'
cat "$HOME/.ticket/state/maintenance.lock"
git -C "${STORE:?}" rev-parse HEAD | cmp - "${EVIDENCE:?}/head"
git -C "${STORE:?}" status --porcelain -- tickets
```

Go on only if `complete` and `maintenance.owner` are `true`, `holder_pid` is the service's pid and the one in the lock file, `cycles` rises, `sync.last_error` is absent, HEAD has not moved and no ticket is modified. `journal_errors` may list only projects with no checkout on Studio. Otherwise see [The service is wrong before any client is switched](#the-service-is-wrong-before-any-client-is-switched).

### The stop point

Everything up to here is undone by stopping the service and starting the old watcher. **The next step is the stop point.** Once one client names the service, no old writer is started again, on any machine, except by the [reverse transfer](#going-back-after-the-stop-point).

### 5. Switch the clients

Run the rest from a plain terminal, not an agent session. Studio first, then each other machine, with that machine's own token in place:

```bash
printf 'server: %s\n' "${URL:?}" >> "$HOME/.ticket/config.yaml"
tk query --all-projects | cmp - "$EVIDENCE/before.jsonl"
```

`cmp` prints nothing. Its input has to come from the same tk version on both sides: 8.15.0 prints rows without the `actions` field. On another machine compare only the count.

Then:

- start new agent sessions; each starts a `tk serve` that is an adapter onto the service
- start shuttle's jobs, and restart NextBoard, which reads the config only when it starts (`~/.nextboard/bin/nextboard install`). *Neither rehearsed on the real jobs; both binaries were run against the staged service.*
- leave the old clones where they are. Nothing reads them on a switched machine

### 6. Make one change and push one commit

Create a ticket with no acceptance criteria in a project whose checkout is on Studio, from a machine other than Studio if there is one:

```bash
cd <checkout> &&
  tk create "Hosted switch check"
tk add-note <id> "changed through the service"
```

Commit any small change in that checkout with the ticket's ID in the message, and push it. The square brackets are required; without them the commit lands nothing.

```bash
git commit -m "Closes: [<id>] Hosted switch check" &&
  git push
```

*The commit and push were rehearsed by `TestHostedCutoverRecovery`, with real processes and a local remote, and not by hand on the store copy.*

Then, from every client in the [client table](#client-checks):

- the ticket reads `done`, with the note once and one `auto-closed by commit` note
- `ticket_list` gives the same `snapshot` as `/api/status`

### 7. Confirm one owner

On Studio, then on every other machine:

```bash
ps -axww -o pid= -o user= -o lstart= -o command= | grep -E '[/ ]tk (serve|server|watch)( |$)'
git -C "${STORE:?}" reflog -20 --format='%gd %gs'
git -C "${STORE:?}" ls-remote origin refs/heads/main
```

There is one owner when all of these hold:

- there is one `tk server`, on Studio, and its pid is `holder_pid`
- there is no `tk watch run`: hosted tk refuses to start one, so any that runs is old
- every `tk serve` started after its machine's switch. An earlier one still writes the old way; end its session
- every reflog entry since the switch begins `commit:`. A `rebase` or `pull` entry is a commit someone else pushed: another writer is alive
- the remote's revision is the store's HEAD, and only moves when the service commits

Check again the next day. A laptop that was asleep, or a cloud session resumed from before the switch, appears only then.

## Recovery

Never start an old writer against a copy that has diverged. It commits what it finds, rebases it onto the remote and pushes, so its older version of a ticket competes with edits the service has already acknowledged, and its journal lands commits a second time. The store the service was using is the only current one.

### Stop and start the service

Stop it by unloading its job, and wait until the job is gone. Do not use `kill`: launchd or the watchdog would start the server again.

```bash
launchctl bootout "gui/$(id -u)/com.enderrealm.tk-server"
while launchctl print "gui/$(id -u)/com.enderrealm.tk-server" >/dev/null 2>&1; do sleep 1; done
```

The watchdog and the updater leave an unloaded job alone, so the server stays down until it is loaded again. The next login loads it, because its file is still in `~/Library/LaunchAgents`; to keep it down longer, uninstall it.

Start it again:

```bash
launchctl bootstrap "gui/$(id -u)" "$HOME/Library/LaunchAgents/com.enderrealm.tk-server.plist"
```

If launchd defers the start, the watchdog makes it after about 20 seconds. If `bootstrap` fails with `Input/output error`, repeat it, or run the install command from [step 4](#4-start-the-service-on-the-store), which retries it.

Remove the jobs, the updater and the watchdog first. This also waits for the server to exit, and leaves the rest of the service HOME, its binary and logs included:

```bash
deploy/launchd/tk-server-job.sh uninstall
```

### An edit conflicts

`tk sync` reports `sync blocked` in a clone whose edit cannot be rebased. In that clone's top directory:

1. `git diff --name-only --diff-filter=U` lists files here when edits that were not committed yet conflicted with what `tk sync` pulled. It left them in the newest stash, named `autostash` in `git stash list`. Only then, save that stash and keep the store's version of each file listed:

   ```bash
   mkdir -p "${EVIDENCE:?}" &&
     git stash show -p > "$EVIDENCE/replayed-$(git rev-parse --short stash@{0}).patch" &&
     git diff --name-only --diff-filter=U | tee -a "$EVIDENCE/replayed-files" &&
     git diff --name-only --diff-filter=U | xargs git checkout --ours -- &&
     git diff --name-only --diff-filter=U | xargs git add -- &&
     git stash drop
   ```

2. Commit any edits still pending in the paths `tk sync` commits, and rebase. A store may have no `config.yaml` or `catalog.yaml`:

   ```bash
   [ -z "$(git diff --name-only --diff-filter=U)" ] &&
     (for path in tickets config.yaml catalog.yaml; do [ ! -e "$path" ] || git add -- "$path" || exit 1; done) &&
     git commit -m "tk: sync tickets"
   ```

   ```bash
   mkdir -p "${EVIDENCE:?}" &&
     git rebase @{u}
   ```

3. At each stop, save the commit being replayed, keep the store's version of each conflicting file, and go on. Repeat until the rebase finishes:

   ```bash
   git show REBASE_HEAD -- tickets config.yaml catalog.yaml > "${EVIDENCE:?}/replayed-$(git rev-parse --short REBASE_HEAD).patch" &&
     git diff --name-only --diff-filter=U | tee -a "$EVIDENCE/replayed-files" &&
     git diff --name-only --diff-filter=U | xargs git checkout --ours -- &&
     git diff --name-only --diff-filter=U | xargs git add -- &&
     git -c core.editor=true rebase --continue
   ```

   If `git checkout` fails, the store has deleted that file: decide by hand which side stands.

   **Do not use `git rebase --skip`** on a conflict. It drops the whole commit, and one `tk: sync tickets` commit holds every edit that was pending, on any ticket. The gate would then be clear with those edits gone. Use it only if git stops and says the commit is now empty.

4. Every file named in `replayed-files` lost this clone's changes to it, and only those files did. Find them in the saved patches, and enter again what is still wanted:

   - `config.yaml` and `catalog.yaml` first. A project this clone had registered is registered again, in both files, by `tk init` in its checkout:

     ```bash
     cd <checkout> &&
       tk init --yes --project <name>
     ```

     Make any other change to the two files by hand, from the patch. `tk sync` commits it.
   - A ticket, with `tk edit` or `tk add-note`. Two notes appended to one ticket always conflict, so expect notes here.

5. `tk sync`, then run the gate again.

### The service is wrong before any client is switched

Remove the service's jobs, which stops it, then settle the marker it may have left and check that nothing moved:

```bash
deploy/launchd/tk-server-job.sh uninstall &&
  tk sync &&
  scripts/hosted-cutover-check.sh "${STORE:?}"
```

Either start again at step 2, or go back: `tk watch start`, start shuttle's jobs, reopen the sessions. Both are safe any number of times. In the rehearsal the tickets, the journal and both HEADs were unchanged by a service that was started and stopped.

### After the stop point

The rehearsal produced the unreachable client, the stopped service, the frozen `last_attempt`, the old process and the lost `server` line. The other rows were not rehearsed.

| Failed check | What to do |
|---|---|
| A client cannot reach the service | Its writes fail and nothing is queued. Fix the route, token or service. Do not remove `server` |
| The service is down | Every client fails, naming the server. The watchdog starts it again within a minute; `$SVC/watchdog.log` has what it found. If it stays down, `$SVC/server.log` has why. If its job is not loaded, [start it](#stop-and-start-the-service). `tk serve` sessions reopen by themselves; a client connected to `/mcp` itself may need reopening |
| The service is on an old version, or went down in an update | `$SVC/updater.log` says what was refused or put back, and why. If it says the server needs a person, `$SVC/bin/tk` is the previous binary and its job is loaded unless the line says otherwise: settle what `$SVC/server.log` shows, then [stop and start the service](#stop-and-start-the-service) |
| `complete: false` | Reads miss tickets. `diagnostics` names the files; repair them in the store, and make no edits to those tickets meanwhile |
| `maintenance.owner: false` | Another process holds the lock: `holder_pid` names it. End its session or job; the service takes over by itself |
| `last_attempt` stops advancing | Look for a `server` line in the service HOME's config; remove it, then [stop and start the service](#stop-and-start-the-service) |
| `sync.last_error` is set | Clients keep working on the store; its copy on the remote is behind. Fix the remote or credentials. For a conflict, another writer pushed: find it first |
| An old process is found | End it. Then compare its clone with the store before anything is synced from it, and enter missing edits through tk |
| A commit landed twice, or not at all | Not at all: check first that its message has `Closes: [<id>]`, brackets included. Otherwise stop, and look for a second journal owner. Use `tk land <id> --commit <sha>` for one that did not land |
| A machine's config lost `server` | An 8.15.0 `tk init` ran there. Upgrade it, add the line again, and look for edits in its clone |

### Going back after the stop point

The operator decides this, and it starts from the service's own store, never from another clone or the bundle.

First stop every client: end the agent sessions on every machine, and stop shuttle's daemon, watchdog and updater. Close `loom ui`. NextBoard only reads and can stay up. Leave warp's `TICKET_ACCESS` at `hosted`: a cloud session started with `git` clones the store and pushes to it, and no gate here can see it.

Then on Studio, remove the service's jobs, which waits for it to exit. Unloading the job is not enough here: the next login would load it, and start the service beside the old watcher. *The rehearsal of 2026-12-25 stopped a server that launchd did not run.*

```bash
deploy/launchd/tk-server-job.sh uninstall &&
  (cd "${SVC:?}" && HOME="$SVC" tk sync)
```

**Stop if the gate prints `BLOCKED`.** The commands after it then do not run: the config keeps `server` and no watcher starts. Settle each line as in [Pass the gate](#2-pass-the-gate), using the service HOME's `tk sync` above, and run this block again. Do not run its last two commands on their own.

```bash
scripts/hosted-cutover-check.sh "${STORE:?}" &&
  sed -i '' '/^server:/d' "$HOME/.ticket/config.yaml" &&
  tk watch start
```

Then go to each other switched machine. It still names the stopped service, so hosted tk there does not write its clone, and it stays that way until its own gate is clear. `STORE` is that machine's own clone. The clone was clean when it was switched, so the pull only moves it forward to the service's last revision.

**Stop if the pull fails or the gate prints `BLOCKED`.** Something wrote to that clone after the switch, and a `tk sync` there would push it. Leave `server` in the config. Compare the clone with Studio's store, enter missing edits on Studio through tk, move the clone aside, clone the store again in its place, and run this block again.

```bash
git -C "${STORE:?}" pull -q --ff-only &&
  scripts/hosted-cutover-check.sh "${STORE:?}" &&
  sed -i '' '/^server:/d' "$HOME/.ticket/config.yaml"
```

Start a watcher there (`tk watch start`) only if the machine ran one before.

When a machine's `server` line is gone and its gate is clear, start its own jobs and sessions again: shuttle's jobs, new agent sessions, and NextBoard, which has to be restarted because it reads the config only when it starts. On Studio that is after `tk watch start`. *Neither restart was rehearsed on the real jobs.* Do not install the service's launchd jobs again.

Last, when every switched machine has passed its gate, set warp's `TICKET_ACCESS` back to `git`.

## Cloud sessions

The switch does not depend on them. An Anthropic-hosted session is not on the tailnet, and Anthropic documents no way to join it, so after the switch it has no tickets, and it has to say so. Use a session on Studio through Remote Control for ticket work from elsewhere; warp's `docs/cloud-environments.md` lists the other routes, none tried.

Checked with warp 6a07008's `cloud-session.sh` in an isolated HOME, with ticket access `hosted`, a tk built from this repository and a loopback `tk server` (its `cloud-session-test.sh`; no real cloud session was started):

| Session | Result |
|---|---|
| No route to the server, first and repeated start | no `git` or `tk` call, so nothing is cloned, fetched, pushed or synced; exits non-zero: `ticket access unavailable. Tickets are on <host> and this session has no working route to it: …. No ticket can be read or changed from this session, nothing is queued, and no store clone stands in` |
| The same, with a clone left by an earlier start | the same; tk's old config is set aside, and the clone with its unpushed commit is left alone and named |
| A refused or missing token, or a tk without hosted mode | the same, naming the reason |
| A working route | reads and notes tickets through the server, with no clone |

A session already running when `TICKET_ACCESS` changes keeps its clone and can still push. That is why step 1 ends them.

## Rehearsal record

2026-12-25, on Studio (16 cores, macOS), beside the live system. Every process had its own HOME, a copy of the store (about 3,650 tickets) and a local bare remote. ticket was built from cfc2152 and compared with the 8.15.0 release.

These tests run on a small store with the rest of the suite. The first two repeat the transfer, with real processes:

- `TestHostedCutoverRehearsal`: uncommitted, unpushed and conflicting edits, unrelated edits in the commit that conflicts, a project registered on each side, two clones, relationships across projects and into Root, a commit landed before the switch and a live claim. The gate refuses each state and changes nothing; the transfer is abandoned once and repeated; reads, files, journal and history are the same before and after.
- `TestHostedCutoverRecovery`: five clients on two machines. One change and one pushed commit give one landing and one owner, before and after a restart. During an outage every write fails and no store, clone or HOME changes.
- `TestHostedCutoverConflictWithoutCatalog`: the conflict recovery in a store with no `catalog.yaml`, for a registration already committed and for one still in sync's stash. It and the first test run the recovery's command blocks from this file.

The command blocks above were also run from this file, on a copy of the store, with `LISTEN` and `URL` on another loopback port and the process list limited to the rehearsal's own processes. The exceptions are the two blocks with `git commit`, which only the tests cover. After a review, the changed steps were run again on a new copy: the setup blocks twice over, the conflict recovery, and the transfer and its reversal with a second machine, which was a second HOME with its own clone, token and `server` line.

| Observation | Result |
|---|---|
| Gate beside one 8.15.0 watcher and two `tk serve` | 3 blockers, exit 1 |
| Gate, read-only, on the live machine | 25 blockers: the live sessions and daemons |
| `tk watch stop` (new tk) on an 8.15.0 watcher | stopped it |
| Ticket files, journal and HEAD after the transfer | identical |
| `tk query --all-projects`, local then hosted | byte-identical, 3,653 rows |
| Service started and stopped before the switch | nothing changed; gate clear; started again |
| An 8.15.0 clone pushing after the switch | the note reached the store, and the reflog showed a `rebase` entry; `owner` stayed `true` |
| A note on each side of one ticket, the clone's committed together with a new ticket | the rebase stopped on the note alone; the new ticket stayed; after the note was entered again, the store had both notes and the ticket once |
| A project registered on each side, the clone's not committed yet, beside a new ticket | sync left `config.yaml` and `catalog.yaml` unmerged and the edits in a stash; after the recovery and `tk init`, both files had both projects, the ticket was there once and the gate was clear |
| Outage | every client failed, naming the server; store, remote and config unchanged |
| Reverse transfer, 8.15.0 watcher | gate clear; the watcher started at the service's last revision and moved nothing; the next edit reached the remote after the service's |
| Reverse transfer with an 8.15.0 `tk serve` still alive | the service exited, then the gate printed 1 blocker; `server` stayed in the config and no watcher started. With that process ended, the same block passed the gate, removed `server` and started the watcher |
| Reverse transfer, second machine, an 8.15.0 tk having written its clone after the switch | 1 blocker; `server` stayed in its config. With the edit entered on Studio and the clone replaced, the same block passed the gate and removed `server`; the clone was at Studio's revision with the service's note, and its next edit reached Studio once |
| MCP sessions after a restart | 3 of 5 clients had to open a new one |

Not rehearsed: a release install, launchd jobs (rehearsed [later](#the-launchd-jobs)), the Caddy route, the real remote (only read, under another HOME, which its SSH access did not depend on), stopping Shuttle's jobs, a second physical machine, a real cloud session. `--loom-bin` and `--shuttle-url` were not used. The store copy held no live claim; the test covers one.

### The launchd jobs

2026-12-28, on Studio (macOS 27.2.1), by `TestServerLaunchdJobs`, with a label, HOME, store and port of its own. It is skipped unless asked for, since it loads real jobs:

```bash
TK_LAUNCHD_TEST=1 go test ./cmd/ -run TestServerLaunchdJobs -v -timeout 30m
```

launchd was deferring starts at the time, so these are recoveries from the real fault as well as from a job made to need one.

| Observation | Result |
|---|---|
| Server killed, job as installed | launchd left it at `pended nondemand spawn = inefficient`; the watchdog had it answering after 16 s |
| Server's job loaded without `KeepAlive` and `RunAtLoad`, then killed | answering after 20 s, both times |
| After each | one server process, and it owned maintenance |
| Watchdog killed | launchd started it again |
| Server's job booted out | nothing started it in 45 s, with the watchdog running |
| Bootstrapped again | left at `pended nondemand spawn = speculative`; answering after 17 s |
| Install over the same definition, then over a different one | not restarted; replaced and restarted |
| Uninstall, twice | both jobs, their files and the server gone |

The watchdog's own job avoids the deferral. In trials with throwaway jobs, launchd deferred `RunAtLoad`, `KeepAlive` set to `true` and `StartInterval`, for as long as was watched (up to 150 seconds), and started jobs that had `KeepAlive` with `PathState`, or `StartCalendarInterval`. The watchdog has both. Nothing watches the watchdog beyond that: if macOS came to defer those too, a stopped watchdog would stay stopped, and `launchctl print` on its label would show no `pid`.

The updater's job was added on 2027-01-01 and rehearsed the same way, with releases served on loopback, four clients adding notes without pause, and one `tk serve` session and the CLI used after each update. The same run repeated the checks above.

| Observation | Result |
|---|---|
| A release published, and nothing run by hand | installed at the next five-minute mark; the server was stopped and confirmed on the new version in 2 s |
| A release whose server exits at once | put back after the two minutes it has to come up; 2 s later the previous version answered |
| The next run after that | did nothing |
| Notes the server acknowledged, 12,409 | all in the store, once each; the calls made while it was down failed |
| The `tk serve` session and the CLI | worked after both |
| The watchdog, with the server down for two minutes | did nothing; afterwards a killed server was answering after 7 s |

Going back by hand, as in the README, was rehearsed the same day under a label of its own.

Not rehearsed: a logout or restart of the Mac, and these jobs under the live label.

### Client checks

Each client was built from its committed HEAD. "Staged service" is a real `tk server` over the copied store, and the client a machine whose config names it.

| Client | Version | Driven how | Result |
|---|---|---|---|
| tk CLI | cfc2152 | real binary, staged service | reads, create, note; refuses `sync` and `watch` |
| Local agents (`tk serve` adapter) | cfc2152 | real processes, in the tests and in the measurement below | reads and writes; does not start while the service is down |
| Agent on `/mcp` | cfc2152 | in the test | same graph as the others |
| warp's `/work` and rendering | 6a07008 | its suites, real tk and a loopback server | pass: preflight, contract, verify, land, outage |
| NextBoard | 32ead42 | real binary, staged service | 3,654 tickets read in 0.5 s; follows revisions; shows the outage over its last read; opens no store file |
| Shuttle | 6b9cb03 | real binary, staged service, for one agent's ticket inputs (`run --dry-run`); its hosted suite against a `tk server` from cfc2152 | pass: catalog, admission, runs, refused writes. The daemon itself was not run: it needs the login keychain |
| Weft | 0c0c941 | real `weft-worker` against a `tk server` from cfc2152, by its `LandThroughTkTests` with its tk replaced by a hosted one | pass: verify, land to `testing` and `done`, reconcile |
| Loom | 9196639 | real `loom relevant`, staged service; its hosted suite against the ticket commit it pins (bf97222) | pass: relevant knowledge, missing ticket, filing, outage |
| Cloud sessions | 6a07008 | [above](#cloud-sessions) | unavailable, as intended |

Of these, only tk 8.15.0 and the versions in the [inventory](#inventory) are installed.

### Measurements

The same workload before and after: 19 `tk serve` sessions, 18 of them each calling `ticket_show`, `ticket_list` and `ticket_frontier` with a 2 s pause and one adding a note 0.5 s after the last was acknowledged; two board readers running `tk query --all-projects` with a 2 s pause; and maintenance every 5 s over six project checkouts. It ran for 60 s after 20 s of warm-up, three times each way, alternating:

```bash
scripts/hosted-cutover-load.py before <tk 8.15.0> <store> --checkout <project>=<repo>...
scripts/hosted-cutover-load.py after <tk cfc2152> <store> --checkout <project>=<repo>...
```

*Before* is 8.15.0 with a `tk watch run`; *after* is one `tk server` with the sessions as its adapters. Live work shared the machine (load average 14.8 at the start, 22 to 80 during the runs), so read the differences and not the exact values. The script has since gained a random token for each run, cleanup after a failure and a non-zero exit when a client stops early; the workload is the one measured.

| Run | CPU, s | Mean cores | Reads: n, p50, p95, max (s) | Notes: n, p50, p95, max (s) | Board: n, p50, p95, max (s) | Lock timeouts |
|---|---|---|---|---|---|---|
| Before 1 | 596.2 | 7.13 | 744, 0.885, 1.873, 3.494 | 10, 3.812, 23.553, 23.553 | 34, 1.590, 2.955, 3.196 | 3 |
| Before 2 | 596.4 | 6.93 | 762, 0.816, 1.810, 3.248 | 7, 4.398, 23.362, 23.362 | 34, 1.416, 3.354, 3.526 | 0 |
| Before 3 | 622.0 | 7.30 | 807, 0.726, 1.814, 2.965 | 9, 3.959, 13.368, 13.368 | 36, 1.331, 2.921, 3.290 | 2 |
| After 1 | 171.4 | 2.04 | 1188, 0.201, 0.673, 1.380 | 56, 0.490, 1.394, 1.530 | 40, 1.016, 2.434, 2.466 | 0 |
| After 2 | 174.0 | 2.07 | 1185, 0.191, 0.684, 1.546 | 57, 0.512, 1.186, 1.429 | 40, 1.021, 2.288, 2.415 | 0 |
| After 3 | 176.9 | 2.11 | 1236, 0.172, 0.577, 1.533 | 56, 0.553, 1.204, 1.552 | 40, 1.008, 2.302, 2.601 | 0 |

- CPU is that of every tk process and its git children, start-up and warm-up included.
- The note time is the whole call, which includes the wait for the store lock; the wait alone was not measured. With so few notes in *before*, p95 is the maximum.
- Lock timeouts are `store lock timed out` lines, from the background cycles' logs. No client call returned one.

Counts come from one more run each way, with builds of the same two versions that log each full read of the store and a wrapper that logs each git process. The logging costs time, so that run is not in the table above.

| In 60 s | Before | After |
|---|---|---|
| Full reads of the store | 530, for 740 client calls | 116, for 1,276 client calls |
| git processes | 8,211 | 1,382 |
| Lock timeouts | 3 | 0 |
| tk processes, most at once | 22 | 22 |
| of which sync and journal | 20 | 1 |

### Remaining deviations from one owner

- **The number of processes does not fall.** Each agent session still has a `tk serve`; it is now an adapter with no store.
- **The store is still read in full about twice per write**, 116 reads for 53 notes. Reads by clients come from memory.
- **Single ownership is not enforced against tk 8.15.0 and earlier.** Only the procedure removes them.
- **Verification runs on the client**, in its checkout and under its own `verify_timeout`. The service records the result.
- **An MCP session does not survive a restart.** `tk serve` opens another by itself on the next call (`ticket/reopen-hosted-tk-4085`); a client connected to `/mcp` itself has to.
- **`TK_STORE_ROOT` still gives a local store.** It never syncs.

### Production was not touched

Landing this change adds a document, two scripts and tests; none is run by an installed tk, a job or a client, and no config is changed. A fingerprint taken before (23:28 UTC) and after (00:13 UTC) the rehearsal was the same for: `~/.ticket/config.yaml`, the store's shared config, the installed tk, loom and shuttle binaries, the watcher's pid and start time, the LaunchAgents and the running loom, shuttle, NextBoard and weft jobs, and the absence of a server token and a maintenance lock. The store's HEAD moved, because the live watcher commits to it.

## Live switch

Studio switched to the hosted service on 2026-12-28. Its server job was written by hand that day, before `deploy/launchd` existed, and had no watchdog. One command, from a checkout of this repository, adopts it:

```bash
deploy/launchd/tk-server-job.sh install
```

The hand-written definition and the one rendered with the default names were compared on 2026-12-28 and said the same, so this added the watchdog and did not restart the server.

Run the same command again to adopt the updater. The server's definition has changed since, to run `$SVC/bin/tk`, so this restarts the server once. First `brew upgrade ticket`, so that the binary it copies is a release after 8.19.0: those report their version, which an update is confirmed by, and the service then starts on the version it is meant to be on.
