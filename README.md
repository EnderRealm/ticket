# ticket

A git-backed issue tracker for AI agents. Rooted in the Unix Philosophy, `tk` is inspired by Joe Armstrong's [Minimal Viable Program](https://joearms.github.io/published/2014-06-25-minimal-viable-program.html) with additional quality of life features for managing and querying against complex issue dependency graphs.

Tickets are markdown files with YAML frontmatter stored in a central repository. This allows AI agents to easily search them for relevant content without dumping ten thousand character JSONL lines into their context window.

## Install

### Homebrew (macOS / Linux)

```bash
brew install EnderRealm/tools/ticket
```

To upgrade after a new release:

```bash
brew update                        # fetch latest tap metadata
brew upgrade ticket
```

### From source

Requires Go 1.25+.

```bash
git clone https://github.com/EnderRealm/ticket.git
cd ticket
go build -o ~/.local/bin/tk .
```

## Build

Local development:

```bash
go build -o tk .
```

Release builds inject the version via ldflags:

```bash
go build -ldflags "-X github.com/EnderRealm/ticket/v8/cmd.Version=8.0.0" -o tk .
```

Dev builds (`go build` with no ldflags) automatically show the git commit and dirty state via `runtime/debug.ReadBuildInfo`:

```
tk version
# dev (a1b2c3d, dirty)
```

## Getting Started

After installing, initialize from any project directory:

```bash
# First project — creates central store and registers the project
cd ~/code/myproject
tk init --central-root ~/code/forge-data/tickets
```

On a second machine, point at the same repo:

```bash
# Clone the repo that holds your tickets
git clone git@github.com:YourOrg/forge-data.git ~/code/forge-data

# Initialize and register projects
cd ~/code/myproject
tk init --central-root ~/code/forge-data/tickets
```

Subsequent projects on the same machine just need `tk init` (central root is remembered).

## Configuration

Config lives in `~/.ticket/config.yaml` (created by `tk init`):

```yaml
central_root: /Users/you/code/forge-data/tickets
git_email: tk@local
git_name: tk
sync_interval: 5s
verify_allow:
    - go
    - make
projects:
    myproject:
        path: /Users/you/code/myproject
        verify_timeout: 5m
        verify_checkouts:
            - /Users/Shared/clones/myproject
```

Shared project registry (store type, auto_link, auto_close, etc.) is stored in `<central_root>/config.yaml` and synced via git alongside tickets — see [Commit Journal](#commit-journal) for what the two auto flags decide.

`verify_allow` lists the programs `tk verify` may run — see [Verifiable Acceptance Criteria](#verifiable-acceptance-criteria). It is read from this local file only; a `verify_allow` in the shared config is ignored.

`verify_timeout` bounds each of that project's verify commands, as a Go duration (`300s`, `5m`); unset it defaults to 120s. It is read from this local file only too, and a value that is not a positive duration refuses every verify command in the project rather than falling back to the default.

`verify_checkouts` lists further checkouts of that project on this machine, beside `path`, for a machine that keeps a second clone — one a harness cuts its worktrees from, say. `ticket_verify`'s `dir` then also accepts each listed checkout and any linked git worktree of it. Write absolute paths: a relative or empty entry matches nothing, and `~` is not expanded. An entry missing from this machine is skipped, and the others still apply. It is read from this local file only; a `verify_checkouts` in the shared config is ignored, since whoever can write the store could then choose where commands run. Nothing else changes: `path` is still where a run with no `dir` executes and what resolves a directory to the project, the commands run under the same `verify_allow` and `verify_timeout`, and a clone that is not listed is refused even when its origin is the project's.

`server` and `server_token_file` put the machine in [hosted mode](#hosted-mode-server), and are read from this local file only.

`--repo` accepts a registered project name or a repository path and overrides
project resolution for a single command. Project names resolve through the
configured path first, before the value is treated as a filesystem path.

### Where tickets live

Every command resolves one way: the repo — the configured path for a project name passed to `--repo`, a path passed to `--repo`, or else the working directory — to the project that repo owns in `<central_root>/tickets/<project>/`. There is no second kind of store. A repo that owns no project is an error naming it rather than a store minted on the spot, since a directory nothing else reads would orphan whatever landed there; `tk init` registers the project.

tk no longer reads a `.tickets/` directory inside a repo, and nothing deletes or rewrites one. What a repo still holding it sees depends on whether the repo resolves to a central project:

- A repo that owns no project gets the error above, which also names the directory and points at `tk init`.
- A repo that resolves to a central project gets no error and no warning about the directory from the working directory or `--repo`: the `.tickets/` goes unread and stays where it is, and a ticket that exists only there stays out of every listing until it is imported. For a repo whose path the config records, the working directory, `--repo` and `tk move` all use the central project. A repo reached only by the git-remote or basename fallback is read through the same project but refused as a `tk move` target by path, as described under [Moving Tickets Between Repos](#moving-tickets-between-repos).

In either case `tk init` in that repo imports the tickets into the central store and leaves the original in place as a backup. The import goes through the same validating boundary every write passes, as one batch: a child resolves against the epic beside it, a file that does not parse names itself and stops the migration, a batch the graph refuses (a child naming a parent that exists nowhere) leaves the central store untouched, and a catalog requiring a feature this binary lacks refuses it like any other write. A file whose ID the central store already holds is skipped, not merged: the central ticket stays as it is and whatever differs in the stale file is not carried over. That also makes a repeated import a no-op; the summary reports `imported:` and `skipped:` counts.

Running `tk init` in a repo that is already registered registers it again, which is more than the import: the project's path becomes that repo's git top level. The project's other settings are kept — `auto_link` and `auto_close` stay as they were, so a journaling opt-out survives the re-run, and so do `verify_timeout`, `verify_checkouts` and the registration date.

In a store that has been activated — its `catalog.yaml` requires a feature — `tk init` also catalogues the project as kind `project`, unless the catalog already lists it (an existing entry keeps its kind), and writes its `.namespace` marker, under the store lock, so `tk activate --dry-run` still reports the store already activated. A re-run catalogues a registered project an earlier tk left out. A store with no catalog is left for `tk activate`.

## Agent Setup

Add this line to your `CLAUDE.md` or `AGENTS.md`:

```
This project uses a CLI ticket system for task management. Run `tk help` when you need to use it.
```

Claude Opus picks it up naturally from there. Other models may need additional guidance.

If you used tk's old terminal browser, Loom's dashboard, Bobbin or NextBoard, [Moving to the tk dashboard](docs/ui-migration.md) lists the supported route for each job.

## Usage

`tk help` (or `tk --help`) prints the command index below. `tk <command> --help`, or `tk help <command>`, prints that command's own help: what it does, its flags and examples.

```
Usage: tk <command> [args]      tk <command> --help for details

Viewing:
  show <id>...           Display ticket details (IDs match on prefix)
  ls, list               List tickets (done/closed hidden; --all shows them)
  frontier               Ready tickets whose deps are testing, done or closed
  search <query>         Search tickets by relevance
  query [jq-filter]      All tickets as JSONL, optionally filtered
  audit [cause]          Summarise store findings by cause

Creating & Editing:
  create [title]         Create a ticket
  edit <id>              Update ticket fields
  edit --acceptance <t>  Set a body section (also --design, --test-results)
  add-note <id> [text]   Append a timestamped note (stdin if no text)
  attach <id>            Attach a before or after picture by its https link
  detach <id>            Remove a before or after attachment
  claim <id> --owner <o> Claim a ticket for a bounded time (--ttl, default 2h)
  release <id> --owner   Release an owner's claim on a ticket
  move <id> <project>    Move an isolated leaf ticket to a project or _root
  delete <id>...         Delete tickets

Dependencies & Links:
  dep <id> <dep-id>      Add dependency (--cargo names what flows)
  undep <id> <dep-id>    Remove dependency
  dep tree <id>          Show dependency tree
  link <id> <id>...      Link tickets (symmetric)
  unlink <id> <id>       Remove link

Verification & Landing:
  criteria <id>          List a ticket's parsed acceptance criteria
  verify <id>            Run acceptance-criteria verify commands
  verify --policy        Policy in force; --launcher <w> runs via argv prefix
  land <id> --commit <s> Record the landed commit; testing or done
  pass <id>              Pass a testing ticket; done
  fail <id> --check <n>  Fail a testing ticket with a --note; ready
  retest <id>            Undo the last pass or fail; testing
  mark <id> <result>     Mark a generic ticket done, failed or not-needed
  unmark <id>            Undo the last mark; the status before it

Setup, Server & Journal:
  init                   Register a project named ^[a-z0-9][a-z0-9-]*$
  project rename <o> <n> Rename a project, its directory and every reference
  status                 System status and project overview
  sync                   Sync ticket changes to git
  serve                  Start MCP server on stdio
  server                 Serve Weaver and API [--shuttle-url] [--loom-bin]
  activate               Activate Root and cross-project parents
  watch start|stop|status|logs   Background git commit watcher
  recompute              Rebuild commit journal from git history

Global flags:
  --project <ns>         Operate on a central-store namespace (_root for ideas)
  --repo <name|path>     Operate on a registered project or repo
  --json                 JSON output
Statuses: backlog -> ready -> open -> testing -> done; closed = won't fix.
testing = landed, waiting on a person's test; its dependents are not blocked.
An epic's status is derived from its children; see tk edit --help.
--workflow-kind generic marks work no run can do; see tk create --help.
```

A project name is registered only if it matches `^[a-z0-9][a-z0-9-]*$`, the grammar the weft-service/v2 contract carries; `_root` is the one reserved exception and is never registered as a project. `tk init` lowercases a name it derived from the git remote or the directory when that alone makes it valid, and says so on stderr; it refuses a derived name that still breaks the rule, and a `--project` that breaks it, naming the rule and writing nothing. A name the central store already registers is joined as it stands, even outside the rule — from a re-run, another checkout or another machine, first-time setup included — so the config still loads, the project's tickets still read and write, and no lowercase twin is registered on the same directory; `tk audit` reports the name as the `project-name` cause, for renaming with `tk project rename`. A config entry matched by path that is not registered with the central store is held to the rule like a derived name, and the registration replaces it. A name differing only in case from a registered project is refused, naming that project, since on a case-insensitive filesystem the two would share one store directory.

`tk project rename <old> <new>` renames a registered project: its store directory `<central_root>/tickets/<old>/`, its key in the shared config and this machine's local config (`path`, `verify_timeout` and `verify_checkouts` move with it), its catalog entry, and every qualified `<old>/<id>` reference in any ticket's `deps`, `links`, `parent`, `dep-cargo` keys and `implementation` field. Bare IDs and prose — descriptions and notes — are left as written, and every ticket keeps its bare ID and its content. It is one write under the store lock, so every reader sees either the old name or the new one, and afterwards `<old>/<id>` resolves nowhere, even on a filesystem where the old directory path still reaches the new directory. It refuses, changing nothing, when `<new>` breaks the name rule, is already registered, already has a store directory or catalog entry, or differs only in case from another registered project; when `<old>` is not registered; and when the store cannot be read whole. A rename that only changes case (`NextBoard` to `nextboard`) is allowed. It prints every ticket it rewrote, with the fields, and every file it moved or wrote. In a git store a case-only rename also commits the directory move — git on a case-insensitive filesystem cannot stage it from the working tree — and the next `tk sync` commits the rest and pushes.

A second machine picks up a rename made on another one by running `tk sync`, then the same `tk project rename <old> <new>`. That is the one case where a registered `<new>` is not refused: when the shared store already carries the rename — `<new>` registered with a store directory, `<old>` neither registered nor catalogued — and this machine's local config still keys its entry by `<old>`, only that entry moves to `<new>`, keeping this machine's path, and the directory's spelling on disk is corrected if the pull left the old one. Any other state short of that is refused as an ordinary rename would be.

The sections below cover each area in depth. The verify policy — where commands run, `verify_allow`, `verify_timeout` and the MCP tool's narrower `dir` — is in [docs/verify.md](docs/verify.md).

### Statuses

Tickets use a simple status model:

| Status | Meaning |
|--------|---------|
| backlog | Waiting for grooming |
| ready | Available to work |
| open | Currently being worked on |
| testing | Landed, and waiting on a person to test it |
| done | Completed |
| closed | Not an issue, duplicate, etc. |

A `testing` ticket's change has landed, so it no longer holds up other work, and a person still has to look at it, so it is not finished:

- As a dependency it is satisfied. The tickets that depend on it are not blocked and can enter the frontier, as with a `done` or `closed` dependency.
- It is not work to pick up: `tk frontier`, `ticket_ready` and `ticket_frontier` leave it out, and `ticket_blocked` does too, since its own dependencies no longer hold anything up.
- `ticket_inbox` lists it with the action `test`. A parked `question` or a `waiting_on` on it still makes it `blocked`, as on any ticket; an unfinished dependency does not.
- Its epic reads `open` while it waits, and counts it under `testing` (see [Epic Status](#epic-status)).
- It has no `closed` date. That is stamped when it becomes `done` (or `closed`).

A ticket lands in `testing` when it has at least one `test:` criterion (see [Verifiable Acceptance Criteria](#verifiable-acceptance-criteria)), otherwise in `done`. One rule decides it wherever a landing is recorded: the `land` action and the commit watcher's auto-close. A person then says what the test showed:

```bash
tk land <id> --commit <sha>              # testing, or done with no test: criterion
tk pass <id>                             # testing -> done, closed now
tk fail <id> --check 2 --note "Clipped"  # testing -> ready
tk retest <id>                           # undo the last pass or fail, back to testing
```

`--check` is a failed criterion's 1-based index among the ticket's `test:` criteria, repeated for each; a fail needs at least one and a note. A ticket that failed and lands again goes back to `testing` by the same rule. Landing a commit that was already tested runs the rule again too, so it returns a passed or failed ticket to `testing`: a retry of one landing should reuse its `--action-id`, which returns the recorded outcome instead. The four are transitions of `ticket_apply_action` as well, and the CLI goes through the same protocol: `--action-id` makes a call safe to retry, `--note` replaces the default note, and `--json` prints the ticket's `id`, `status` and `last_test`, the `receipt` and `replayed`. See [Observer actions](#observer-actions) for what each is refused on.

The last test standing is `last_test` in `ticket_show` and `tk query`: `result` (`passed` or `failed`), `checks` (each failed criterion's `index`, and its `text` as it read at the test, which a later edit of the criteria does not change), the fail's `note`, `at`, `by` (the declared source) and `commit` (the `outputs.commit` that was tested). The tests are kept in the ticket's `tests` frontmatter block; `retest` removes the last, and `last_test` is then the one before it, or absent. `tests` and `last_test` are reserved names and cannot be extra fields.

### Types

| Type | Purpose |
|------|---------|
| epic | Container for related features |
| feature | New functionality |
| bug | Defect fix |

The hierarchy is one level deep: a ticket's `parent` must name an epic in the same project, and an epic itself has no parent. `tk audit` reports tickets that break the rule.

### Workflow Kinds

Beside its type, a ticket says how it is worked in `workflow_kind`. Absent, or `coding`, is work a run does in a repository — every ticket written before the field existed. `generic` is work no run can do: a step a person takes, such as installing a build on a phone or restarting a server on another machine, or an event to be observed, such as a release going out. Any other value is refused on every write, naming the field.

A generic ticket can carry `how`, an ordered list of steps, and `commands`, an ordered list of shell commands. Each entry is one non-empty line — an empty entry or one with a line break is refused — and is kept exactly as written, so a command reads back byte for byte whatever quotes, `#`, `:`, `&&`, `|` or `$(...)` it holds. tk never runs them.

Some steps are about one machine — restarting a watcher on the MacBook, installing a build on the Studio — and whoever runs a step's commands, a person or a harness, runs them on the machine they are on. A generic ticket can therefore carry `machine`, the name of the machine its commands are for, so they are not run on the wrong one. It is optional: absent, the commands are for whichever machine they are read on. It is one line, kept exactly as written, and a line break is refused. It is a label and nothing more: tk itself runs nothing on that machine, or on any other — it never connects to a machine, and never runs a command remotely.

```bash
tk create "Install the build on a phone" --workflow-kind generic \
  --how "Open TestFlight on the phone" --how "Install the latest build" \
  --command "xcrun devicectl list devices"
tk edit <id> --command "make deploy"     # replaces the list
tk edit <id> --how ""                    # clears it
tk edit <id> --machine "Studio"          # the machine the commands are for
tk edit <id> --machine ""                # clears it
tk edit <id> --workflow-kind coding
```

`ticket_create` and `ticket_edit` take `workflow_kind`, `how` and `commands` as arrays of strings, and `machine` as a string; on `ticket_edit` an array replaces the list and an empty array clears it, and an empty `machine` clears it. The four names are reserved and cannot be extra fields.

Ready work is what a run can start, so `tk frontier`, `ticket_ready` and `ticket_frontier` leave a generic ticket out, whatever its status. As a dependency it counts like any other ticket: a ticket that depends on it stays blocked until it is `testing`, `done` or `closed`, and then shows up in ready work as usual. `ticket_inbox` and `ticket_blocked` are unchanged.

A step done by hand has no commit and no run, so a person says it happened with a mark, through the action protocol (see [Observer actions](#observer-actions)):

```bash
tk mark <id> done --note "Installed build 412"       # done
tk mark <id> failed --note "TestFlight is down"      # status unchanged: the step stays with the person
tk mark <id> not-needed --note "Shipped another way" # closed
tk unmark <id>                                       # undo the last mark, back to the status before it
```

Each mark requires a note, and is refused on a ticket that is not generic, since a coding ticket finishes by landing, and on an epic. A ticket that depended on one marked `done` or `not-needed` is no longer held. The last mark standing is `last_mark` in `ticket_show` and `tk query`: `result` (`done`, `failed` or `not_needed`), `note`, `at` (when), `by` (who: the declared source), `host` (where: the machine that recorded it, as its host name read at the write) and `prior` (the status before the mark). The marks are kept in the ticket's `marks` frontmatter block; `unmark` removes the last and restores its `prior`, and is refused when no mark stands or the ticket no longer holds the status that mark left. `tk mark` and `tk unmark` take `--note`, `--action-id` and `--json` as `tk pass` does, and `unmark` has a default note. `marks` and `last_mark` are reserved names and cannot be extra fields.

A `tk ls` and `tk search` row shows it in a `KIND` column beside `TYPE` (`tk frontier` drops the column, as it drops `STATUS`: every row there is coding). Every `tk query`, `tk frontier --json` and MCP listing row (`ticket_list`, `ticket_ready`, `ticket_frontier`, `ticket_blocked`, `ticket_inbox`, `ticket_search`) carries `workflow_kind`, `coding` when the ticket stores none, so a consumer never infers it; the file keeps exactly what was written. `tk show`, `ticket_show` and `tk query` carry `how`, `commands` and `machine`.

### Epic Status

An epic's status is not set, it is computed from its children — all of them, in every namespace of the central store, before any project filter is applied. Once the catalog requires `cross-project-parents`, a leaf in any project may name an epic in any other as its parent, and the epic derives from the full set: a `tk ls` in one project shows that project's slice of the children, never a different status for the epic. Until the feature is required, a foreign parent is refused on write and a legacy file holding one is a relationship issue rather than a child.

References are read relative to the ticket that holds them: a bare `parent`, dep or link names the ticket's own project, and a qualified one names its own. Nothing searches other projects to interpret a bare reference, so identical bare IDs in two projects never join. New references are written qualified (`project/id`); references written before that stay as they are and keep meaning the local ticket.

| Children | Epic reads |
|----------|------------|
| `abandoned: true` and all children done or closed | closed |
| none | backlog |
| any child open or testing | open |
| all done | done |
| all done or closed, at least one closed | closed |
| anything else | backlog |

`done` and `closed` say different things about a finished epic: `done` means the work completed, `closed` means it did not. An epic whose children were every one abandoned reads `closed`. So does one whose children were moved to another repo before `tk move` was limited to isolated leaves: the closed copies they left behind still count as its children.

An epic never reads `ready` — `ready` means "available to pick up" and an epic is not picked up directly. Nor does it read `testing`: a testing child's change has landed and a person has yet to look at it, so the epic reads `open` until the child leaves the status, even when every other child is finished. Setting an epic's status by hand is refused; change its children instead.

An epic's completion date is derived alongside its status: it is the date its last child reached a terminal state, and it is blank while the epic is not terminal. Nothing writes an epic when a child of it finishes, so `tk show` and `tk query` read the children rather than a date on the epic's own file — an epic's file stores no completion date at all.

An abandoned epic is the exception, because the abandon is what closes it: the edit that abandons it records `abandoned-at` beside the flag, and while it reads `closed` its completion date is the later of that and its last child's — the child's when one reopened after the abandon and finished again. Taking the abandon back clears the date. An epic abandoned before `abandoned-at` was recorded has no date for the decision and renders none, rather than a child's date the abandon may have come long after; setting it `closed` again records one.

The one exception is abandoning an epic: `tk edit <epic> --status closed` records `abandoned: true` on the epic and closes every non-terminal child in the same action (children that already finished keep their `done`). A `testing` child is closed with the rest: its code stays on main, and closing it ends the wait. The abandoned epic reads `closed` only while every child is terminal, so reopening one un-closes the epic until it finishes again. Setting any other status takes the abandon back, whatever the epic reads at the time. The children the abandon closed are reported with the edit — named on `tk edit`'s own line, returned by MCP `ticket_edit` as `closed_children` — so a write that mutated other tickets says so.

Changing a ticket's type to `epic` is judged the same way: `tk edit <id> --type epic` on its own is one ordinary edit and the status it carries back is not read as a decision, while a status set in the same call is a status set on the epic that edit makes — `closed` abandons it, anything else is refused.

Only a status a writer actually set counts as either decision: `tk edit --status` or the `status` argument to MCP `ticket_edit`. A status that merely rode along with an edit to some other field is not a decision and is never judged as one — it can neither record an abandon nor be refused for disagreeing with the children. Writes tk makes on its own behalf express no intent either: `tk move` closes the source copy of the isolated leaf it moved, to record that it left, and touches no other ticket, and a commit carrying `Closes: [<epic-id>]` closes nothing — the commit watcher skips epics with a warning, since an epic is closed by its children. `tk move` refuses every epic, since its children would be left naming a closed copy, so a move never closes one.

The intent lives in its own field because `status` on an epic is what every reader is shown and therefore what every edit carries back: an edit to a title or a note round-trips the flag unchanged, where it would otherwise drop or invent one. An epic's `status:` field is advisory — the derivation never reads it — so a value left there by an unrelated write means nothing.

Epics written before statuses were derived keep whatever `status` their file holds, and it is ignored: an epic closed by hand back then reads as its children imply until it is closed again. Nothing was migrated and no file was rewritten, so `tk audit` reports every epic that now reads a different status than its file stores. An epic whose file stores `closed` with no `abandoned` flag is listed separately as `stored-closed`: that is either a hand-close from before the change or a derived `closed` that some write carried into the file, and nothing in the file tells the two apart. Re-record the ones that should stay abandoned with `tk edit <id> --status closed` — and do it before editing those epics, because the stored value is the only surviving trace of the decision and the next write of the epic replaces it with the derived one.

Neither class is confined to the migration, so the report does not empty out: every write of an epic stores the status it derived at that moment, which the next change to a child makes stale, and an epic that derived `closed` at the time of a write comes back as `stored-closed`. A stored value is evidence of a decision only on a file older than derived statuses; on a newer one it is an artifact, and closing the epic to "re-record" it would close a child nobody asked to close.

Deriving from the children means a child the store cannot read is a hole in the derivation. A mistyped value in a ticket's frontmatter costs that one field and nothing else, so long as the loss stays inside that ticket: `abandoned: maybe`, `priority: high` or a `created` that is not a date each drop their own field, and the ticket still lists and still counts toward its epic.

A leaf whose parent does not resolve, is not an epic, or is in another project before the feature is activated is not any epic's child and is not automatically runnable: `tk ready` and `tk frontier` leave it out, and the library reports why through `ticket.RelationshipIssue`. A missing parent is not treated as an active one.

`tk delete` refuses a ticket that any other ticket still names as its parent, a dep or a link, in any project, and `tk edit --type` refuses turning an epic into a leaf while it has children anywhere. Abandoning an epic (`--status closed`) still closes its unfinished children in its own project, but refuses while an unfinished child lives in another project, naming the affected IDs grouped by project — closing another repository's work is not something an edit here does invisibly. Every one of those, and a move, needs the whole store read: an unreadable file or namespace is not proof that nothing references the ticket, so the operation is refused naming the evidence that is missing. Repairs never need that proof — clearing a parent, removing a dep or link, editing text and changing a leaf's status all land on a partial store.

A file that yields no usable ticket cannot count. That covers broken YAML, frontmatter that never closes, and a top-level key repeated by a hand-resolved merge conflict — which YAML refuses before it decodes a single field — but also a *load-bearing* field the decode dropped, because that loss is about other tickets or about the derivation itself, and nothing on the ticket shows it: `parent: [epic-1111]` would leave the ticket silently outside its epic's children, `deps: notalist` would leave it reading unblocked in `tk ready` and `tk frontier`, and `type: [epic]` on an epic's own file would leave it typeless, so the derivation passes over it and it renders whatever stale status its file happens to store, and `workflow_kind: [generic]` would read as coding and put a generic ticket in ready work. An empty parent, dep list or type is a writer saying "none" and reads fine. Every listing that hits an unusable file warns and names it, and while one stands, no epic anywhere in the store reads `done` or `closed`, since the missing ticket could be any epic's child in any project — a project view still carries a failure in another project for that reason. Two files in one project claiming the same ID (`x.md` holding `id: x` beside `zz.md` holding `id: proj/x`) count the same way, as `duplicate-id`: neither answers a reference until the operator decides which is the ticket. So does a namespace that cannot be listed, or one the catalog names that has no directory. `tk audit` reports the same files as `skipped_files`, with `kind: unreadable`, and counts them as the `unreadable` cause, which `tk audit unreadable` lists; whichever form it is run in, it warns that the report is incomplete, in the same block that covers projects it could not read, and the epics in an affected project are reported against the degraded value, so the report never describes a store it read only in part as clean. It counts them as a finding of their own and exits non-zero, so a scripted audit fails on a file no listing yields; a file naming another project is read in full and leaves the exit code alone.

That warning goes to stderr, which an MCP client never sees, so the tools carry it in the response instead: `ticket_list`, `ticket_search`, `ticket_frontier`, `ticket_ready`, `ticket_blocked` and `ticket_inbox` each return `skipped_files` naming every file skipped in the projects they read, with the reason. An entry marked `epic_status_degraded` — an unreadable file, a `duplicate-id`, a `namespace` that could not be read — is one that could be any epic's child in any project, so while it stands anywhere in the store, no epic anywhere reads `done` or `closed`; a project-scoped call carries such an entry from another project for that reason, and only an entry that degrades nothing, such as `foreign-namespace`, is scoped to the project asked for. `ticket_show` on such a file reports `ticket unreadable`, naming the file, rather than `ticket not found`: the ticket is there and the file needs repair, which is a different fix from creating it again.

A file's directory decides which project its ticket belongs to. Ticket files arrive over git, so a project directory can hold a file whose `id` field names another project. A stored namespace that agrees with the directory is redundant and is read as the bare ID — and what follows it has to be a ticket ID, since the namespace is split on the first separator only: `id: proj/a/b` and `id: proj/` yield no ticket at all, and count as unreadable files rather than as another project's, because a file claiming this project's namespace may be any local epic's child. A namespace that disagrees with the directory is a conflict no reader can settle, so the file is not read as that project's ticket at all — it is in no listing, `tk show`, `tk ready` and `tk blocked` never see it, and a bare reference to its ID stays unresolved rather than being answered by a ticket that belongs somewhere else. That was worst when the foreign namesake read `done`: a real blocker whose only match in the directory was such a file dropped out of `## Blockers` altogether and the ticket waiting on it looked ready. Every listing warns and names the file, and `tk audit` reports it as `skipped_files` with `kind: foreign-namespace`, separately from the unreadable ones, as the cause `tk audit foreign-namespace` lists — the audit read it in full, so it does not make the report incomplete, and it is no epic's child, so an epic that was counting it can now read `done`. Move the file to the project its `id` names, or fix the `id` field.

`tk audit` also reports tickets whose stored body is missing content it was meant to carry, in the two shapes an MCP write leaves behind. A section ending in a tool-call envelope fragment — a closing `description`, `parameter`, `invoke` or `function_calls` tag, bare or `antml:`-prefixed — is text that ran past its own parameter: the caller closed the parameter with the wrong tag, the tool-call parser consumed to the end of the call, and every argument after it was absorbed into this one value rather than stored. The `acceptance` a create call believed it sent is exactly what goes missing that way, which is the second shape: a ticket carrying a description with no acceptance criteria states no contract, and is one neither `/capture` nor `/work` accepts. Epics are excluded from that half — a container's children carry the contract — and the count is a census, so it includes finished tickets and backlog stubs alongside the open ones worth acting on. `ticket_create` and `ticket_edit` now refuse a fragment outright rather than storing it — sanitizing it away would leave the ticket just as uncontracted, minus the evidence — and `ticket_create` returns an `empty_acceptance_warning` when the ticket it stored carries a description with no acceptance beside it — the same reading `tk audit` classifies by, so a description carrying its own `## Acceptance Criteria` section does not warn — a warning and not a refusal so stub-first flows still create.

The fragment check is anchored at the *tail* of a section, not a search for the tokens anywhere in it: a ticket may legitimately discuss this markup — the one that asked for the check does — and the corruption always leaves the envelope's terminator at the end of the value, because the parser consumed to the end of the call. Prose quoting a tag ends with its own quoting and passes.

`tk audit` also reports every ticket with acceptance criteria carrying both a `verify:` and a `test:` line, as `two-markers` with `criteria`, the number of that ticket's criteria that carry both. A criterion carries at most one of the two; the `test:` line wins, so the command beside it never runs. `tk create`, `tk edit`, `ticket_create` and `ticket_edit` report it as it is written, and the audit finds the ones already in the store. There is no type exemption, unlike the empty-acceptance half above. The remedy is to remove one of the two lines, or to split the criterion in two. A criterion with no line is not a finding: it is judged by the run (see [Verifiable Acceptance Criteria](#verifiable-acceptance-criteria)).

`tk audit` also reports every ticket whose file still stores a legacy `## Review Log` section, as `legacy-review-log` with the size of the section in bytes. v7 retired the review system and the parser has stripped that section out of the body on every read since, so the section survives only until something writes the ticket — a status change, a priority cycle, an added note — and until then a ticket's Review Log either exists or does not depending on whether anyone happened to touch it. Nothing is migrated and no file is rewritten: the audit lists what is still there, so clearing them is a decision taken once over a known set, and a write that drops one now warns, naming the ticket and the byte count. The content stays recoverable from the store's git history either way.

`tk audit` also reports every project this machine's config registers under a name outside the project name rule (see [Usage](#usage)), as `project-name`, and in `--json` as `project_names`, each with `project` and a `detail` naming the rule and the remedy, a rename with `tk project rename`. Such a project still loads and works; `tk init` would refuse its name now, and weft cannot run it. The finding leaves the exit code alone.

`tk audit` prints all of that as a summary: one line per cause, each carrying that cause's count and the command that lists its tickets — `epic-has-parent`, `parent-missing`, `parent-cycle`, `parent-not-epic`, `parent-cross-project`, `stored-closed`, `stale-status`, `envelope-fragment`, `empty-acceptance`, `two-markers`, `legacy-review-log`, `unreadable`, `foreign-namespace`, `project-name`. The listings can run to hundreds of lines on a real store, which pushed the classes with the fewest findings, and the most to act on, off the top of the terminal, so each is reached on its own: `tk audit <cause>` prints that one cause's listing in full, uncapped, and nothing else. An unrecognised name is refused and exits non-zero, naming the valid ones. `--json` is unaffected by the argument and returns the whole report in either form, and a file that could not be read still exits non-zero in either.

### Verifiable Acceptance Criteria

Acceptance criteria live in the ticket's `## Acceptance Criteria` section as bullets. Only one shape starts a criterion: a line beginning `- ` in its first column. A numbered list (`1. ` or `1) `), `*` and `+` bullets, and indented bullets do not, and neither does prose — text in those shapes is stored as written but holds no criteria. A criterion can declare the command that checks it on a following line indented by at least two spaces:

```markdown
## Acceptance Criteria

- Frontier excludes blocked tickets.
  verify: go test ./pkg/ticket -run TestFrontier
- tk ls output stays readable at 40 columns.
  test: run tk ls in a 40-column terminal; no row should wrap.
- The help text reads plainly.
```

The continuation line says who decides the criterion, which is its `kind`:

| Line | Kind | Who decides |
|------|------|-------------|
| `verify: <command>` | `verify` | tk runs the command |
| `test: <what to look at>` | `test` | a person, on the real build; the text is their instruction |
| none | `judged` | the run's review and its tests |

A criterion carries at most one of `verify:` and `test:`. On one carrying both, the `test:` line decides the kind and the command is kept but never run, since a person left unasked is worse than a command left unrun. `tk create`, `tk edit` (a run writing `-d` or `--acceptance`), `ticket_create`, `ticket_edit` and `tk audit` report it — the CLI on stderr, the tools in `two_markers_warning`, the audit as `two-markers`. It is a report and not a refusal. The first line of each kind wins, and a `test:` line with no text still marks the criterion for a person.

`unverifiable: <reason>` is retired: a criterion no command can check simply has no line. An existing one is still read — the criterion is `judged` and keeps its reason — so no ticket has to be rewritten. A criterion carrying it beside a `verify:` line keeps its command, and the reason is data and is never run. A `verify: unverifiable: <reason>` line, the marker nested inside a verify line, is read as the `unverifiable:` line it states rather than as a command.

`tk criteria <id>` lists a ticket's criteria as tk parses them: each one's index, kind, text and line. `--json` returns the shape the `ticket_criteria` MCP tool does (below).

`tk create` and the `ticket_create` MCP tool also report when a non-closed ticket (any status but `done` or `closed`) in the destination project closely matches the new one — the CLI on stderr, the tool in `similar_tickets` (each candidate's `id`, `title` and `status`, best first, at most five) and `similar_tickets_warning` (the remedy). A match is a title, or a description against an existing body, sharing at least half its words (Jaccard over words of three or more letters, at least three shared). Both fields are omitted when nothing matches. It is a report and not a refusal: the ticket is created either way, and the caller decides whether to fold into the existing ticket instead.

An acceptance section that is not blank but holds no criterion — a numbered list, say, each item with its own `verify:` line — reads as a captured contract in `ticket_show` yet leaves `tk verify` and `ticket_verify` reporting that the ticket has no acceptance criteria. `tk create` and the `ticket_create` MCP tool report it when the ticket is written, as do `ticket_edit` calls and `tk edit` runs that write a description or acceptance value (`-d`/`--acceptance` on the CLI) — the CLI on stderr, the tools in `unparsed_acceptance_warning`. It is distinct from `empty_acceptance_warning`, which means no acceptance section at all, and the two never appear together. It is a report and not a refusal; the remedy is to rewrite each criterion as a `- ` bullet.

Every heading beginning `## Acceptance` opens that section, so a hand-written `## Acceptance Notes` block is part of it: its bullets are criteria too, appended after the earlier block's in body order. The section ends at the next `## ` heading of any kind, so bullets under an unrelated heading are not criteria. `tk verify`, `--criterion <n>` and the `acceptance_criteria` field the `ticket_show` MCP tool returns all read that one section, so the criterion index a consumer reads out of `ticket_show` is the one tk runs. The write matches that read: an acceptance edit (the `ticket_edit` MCP tool's `acceptance` argument, or `tk edit --acceptance`) replaces every `## Acceptance*` block — including one sitting further down the body, after a `## Design` block — with the new text under a single `## Acceptance Criteria` heading where the first block was, leaving whatever sat between them in place. So no block is dropped by the write and none is left behind as stale text, and writing back the section `ticket_show` returned reproduces it rather than duplicating it. A heading counts only where it opens a line: a description naming `## Acceptance Criteria`, `## Test Results` or `## Notes` inline is prose, and an edit spans the real section rather than the mention.

`tk verify <id>` runs each distinct declared command once in the ticket's project directory (from the project's configured `path`, falling back to the working directory), sequentially, each bounded by the project's `verify_timeout` (120s when unset) — a command that overruns is a failure, and its recorded output names the bound that was applied and whether it came from the project's `verify_timeout` or from the default. Criteria whose commands parse to the same argv share that one run, and each reports its status, exit code and output; the next verification runs the command again. A `test:` criterion is reported as `waiting`, and any other with no `verify:` line as `unverified`; neither is a failure.

```bash
tk verify 5c4
# verifying nw-5c46 in /Users/you/code/myproject
# PASS (exit 0) Frontier excludes blocked tickets.
# WAITING tk ls output stays readable at 40 columns.
# UNVERIFIED The help text reads plainly.
# 1 pass, 0 fail, 0 refused, 1 unverified, 1 waiting
```

The command exits non-zero if any criterion failed or was refused, and records the run in the ticket's `## Test Results` section (replacing the previous record):

```
verify 2026-07-31T22:10:00Z: 1 pass, 1 fail, 0 refused, 1 unverified, 1 waiting
checkout /Users/you/code/myproject; acceptance sha256:9f2c…
- PASS (exit 0): Frontier excludes blocked tickets.
- FAIL (exit 1): Blocked tickets render dimmed.
    --- FAIL: TestDimBlocked (0.00s)
        render_test.go:41: got bold, want dim
    FAIL
- WAITING: tk ls output stays readable at 40 columns.
- UNVERIFIED: The help text reads plainly.
```

The waiting count is there only when a criterion waits on a person.

A failing criterion's line is followed by its captured output, each line indented four spaces with control characters replaced, so nothing a command prints can be read back as a heading, a criterion or a note.

The second line is the run's provenance: the directory the commands actually ran in, and the identity of the acceptance contract they ran against — a sha256 over the parsed criteria (text, command, unverifiable claim and reason, and the `test:` line if there is one, in order), so an edit to what a criterion says or runs moves it and whitespace outside the criteria does not. A ticket carrying `implementation: <project>` (below) adds `; implementation <project>` after the directory, and a run started with a `candidate` (MCP only, below) adds `; candidate <name>` to that line. The record says which contract was verified and where; it does not say anyone approved the result.

`tk verify --policy --json` prints the allow-list and the resolved project's `verify_timeout` (120s when unset) that a run would enforce right now, resolved by the code `tk verify` runs with; `ticket_store_info` returns the same as `verify_policy` (the allow-list plus each project's timeout). A config that cannot be read is reported as `allow_error` / `timeout_error` with no list, never as the defaults. Read it before writing a `verify:` line.

`tk verify --json` and a completed `ticket_verify` MCP call return the same structured report, including each command's exit code and captured output, a waiting criterion's `test` text, the actual `dir`, the `implementation` project when the ticket names one, the `acceptance_id` and, when supplied, the `candidate`. The MCP tool executes commands on the server host in the checkout registered for the ticket's project (or for its `implementation` project), or, when asked, in a further checkout `verify_checkouts` names for that project or a linked worktree of either.

Captured output is capped at 4KB per criterion, and the cap keeps the end: test frameworks print their failures last, so the tail is what names the test that failed. A capped output opens with `... N bytes of output truncated from the head`. The same capped output is what the report returns and what the Test Results record carries under a failing criterion.

`ticket_verify` also keeps a failed criterion's whole output, uncapped, in a private file on the server host (a `0700` directory, `0600` files) named by that result's `output_file`, for as long as the job is retrievable: the file is removed when the job is evicted, its session disconnects or the server stops. A suite whose failing target is followed by another target's run is the case the 4KB tail cannot name. A file that cannot be written leaves `output_file` absent and the result's `output` saying why. `tk verify` keeps the same file for a failed criterion, names it as `output_file` in `--json` and prints its path beneath the failure as `full output: <path>`, and never removes it: the file is read after tk exits, so it lives in `$TMPDIR` until something there clears it.

When any command ran, the report (`tk verify --json` and `ticket_verify` alike) carries `context`, what the commands executed under, so a command that fails under one and passes under the other can be compared without rebuilding either environment by hand. tk measures it with a fixed `/bin/sh` probe of its own, launched before the first command in the same directory and the same way — through `--launcher` when one is given — and never screened by `verify_allow`, since it is not ticket content: `dir` (the physical working directory), `limits` (`core`, `data`, `fsize`, `memlock`, `rss`, `nofile`, `stack`, `cpu`, `nproc`, `as`, each with `soft` and `hard` as that shell's `ulimit` prints them, `unknown` where it reports none), `parents` (each ancestor's `pid` and `command` name, never its arguments, from the commands' parent upward), `controlling_terminal` (absent when unknown) and `error` when the probe failed, which never fails the run. It is measured in a child because the Go runtime raises tk's own soft open-file limit and restores it only for the children it starts. Neither `context` nor `output_file` is written to Test Results.

#### Reading the contract and verifying a worktree over MCP

`ticket_criteria` returns a ticket's acceptance criteria exactly as `ticket_verify` parses them — `index` (1-based, the same index `tk verify --criterion` uses), `text`, `kind` (`verify`, `test` or `judged`), `command` if any, `test` (the `test:` line's text) if any, `unverifiable` and `unverifiable_reason` — with `acceptance_id`, the identity of that contract. It runs nothing, and a ticket with no criteria returns an empty list rather than an error. A harness that intends to run or grade criteria itself reads them here instead of parsing the section a second time, so the index it grades is the one tk runs.

`ticket_verify` takes three optional arguments beside `id`:

- `dir` runs the commands in that directory instead of the configured checkout. It is accepted only if it is the configured checkout itself, a further checkout this machine's [`verify_checkouts`](#configuration) names for the project, or the root of a linked git worktree sharing the repository of one of them (its `git rev-parse --git-common-dir`), judged on the resolved path. A subdirectory, an unrelated or nested repository, a directory that is not a git worktree, a missing path, an empty string, and a symlink alias resolving to any of those are refused before anything runs, naming why, and nothing is recorded; the refusal of a directory belonging to none of the accepted checkouts names them. The report and the record name the resolved path. `dir` moves an eligible run; it does not make one eligible: Root, an unregistered project and a missing checkout are refused as before, and the allow-list and timeout are still those of the project whose checkout it is (the ticket's own, or its `implementation` project, below), from machine-local config.
- `acceptance_id` is the identity `ticket_criteria` returned. If the ticket's criteria no longer produce it, the run is refused before any directory is resolved or command starts, naming the identity you read and the current one. Whether or not it was supplied, a run whose criteria change while its commands are running is not recorded: the result comes back with `record_error` saying the contract changed, and the ticket's Test Results are left as they were, so a record never reads as evidence for criteria no command was run against.
- `candidate` is your name for what was under test — a commit, a worktree, a run ID — recorded as supplied (control characters stripped, capped at 256 characters) in the report and the record. It is provenance only.

Calls with `id` alone behave exactly as before: the configured checkout, the quick report shape, the record — now carrying the provenance line — and every refusal. The mid-run rule holds for `tk verify` too: it records through the same path, and a run whose criteria changed while its command ran reports the refusal as the record warning (or `record_error` under `--json`) and leaves the ticket unwritten.

#### Verifying an implementation that lives in another project

Some work is tracked in one project but implemented in another repository — a ticket in `warp` whose code lands in `work-eval`, say. Verifying it in the ticket's own checkout would record that project's code as evidence for the contract, so tk refuses to guess: the association is explicit, and it names a project, never a path.

1. Register the implementation repository on this machine: run `tk init` in its checkout, as for any project.
2. Name it on the ticket: `tk edit <id> --set implementation=work-eval`, or `ticket_edit` with `set: {implementation: work-eval}`.

`tk verify` and `ticket_verify` then run the ticket's commands in the checkout this machine registered for `work-eval` — under that project's `verify_timeout` — and never in the ticket's own checkout. Over MCP, `dir` must be that checkout, a further one `verify_checkouts` names for `work-eval`, or a linked worktree of either; a worktree of the ticket's own project is refused like any other outside directory. The report carries `implementation` beside `dir`, `acceptance_id` and `candidate`, and the record's provenance line reads `checkout <dir>; implementation <project>; acceptance <id>[; candidate <name>]`, so a reader can tell which repository the evidence came from.

The ticket text only selects among checkouts you already registered; authority stays in your machine-local config. A value that is not a plain project name (a path, say), a project with no checkout registered here, and a registered checkout that is missing are each refused before anything runs, naming the `implementation` field, and nothing is recorded — there is no fallback to the ticket's own checkout. A Root ticket is refused whatever the field says. `verify_allow` is unchanged. Remove the field (`--set implementation=`) and verification is exactly as before: the ticket's own configured checkout, its project's `verify_checkouts`, linked worktrees of either, and every existing refusal.

#### Long-running MCP verification

`ticket_verify` waits up to 10 seconds for commands. A quick run returns the existing report. A longer run returns `id`, `verification_id`, and `state: "running"` (or `"recording"` while saving a complete result). This is a pending job, not a verification result. Call `ticket_verify_status` with `verification_id` until terminal; each poll waits at most 10 seconds and never starts commands. On `state: "completed"`, its `report` is the exact report the quick path returns, including criterion failures, refusals, unverified and waiting criteria and any `record_error`. The ticket's Test Results contains the corresponding counts and criterion statuses. `completed` describes execution, not a passing contract: inspect the report.

A client request timeout or cancellation does not cancel the commands. If the start response was lost, recover this session's latest job with `ticket_verify_status` and the ticket `id`. Repeating `ticket_verify` while that ticket is active joins the job only when it asks for the same verification — the same `dir`, `implementation`, `acceptance_id` and `candidate` as the run in flight (an `id`-only repeat of an `id`-only start qualifies); a repeat that differs in any of the four, including one whose criteria or `implementation` field changed since the run started, is refused naming the active run's directory, implementation project (when it has one), contract and candidate, and starts nothing. After the job finishes, a new `ticket_verify` intentionally starts another run. Use status for retrieval. Another session cannot join, inspect or cancel the job, or start the same ticket while it is active in this server.

`ticket_verify_cancel` accepts either `verification_id` or ticket `id` and returns immediately. Poll status while `cancelling`; `cancelled` has no report and leaves the previous Test Results unchanged. Once `recording` begins, the commands have finished and cancellation cannot retract their record. A runner error is terminal `failed` with an `error`, also without a report or ticket record. Repeated cancellation is safe. Neither status nor cancel accepts a directory, command, allow-list or timeout override.

Jobs belong to the MCP session, not to one request. Disconnect cancels running jobs and releases their results; restarting the server loses them too. `tk serve` drains verification workers before it exits, so their command supervision and any complete result being recorded finish before shutdown. The server holds at most 128 jobs and evicts the oldest finished ones when needed. Unknown, expired or foreign IDs return an error and never replay commands. The ticket's recorded Test Results remains durable, but captured command output and job lookup are session-local. Host-local command permissions, per-command timeouts and registered-checkout checks still apply at the start of each new run. On macOS and Linux, cancellation and timeout stop the verification process group, including ordinary child processes of build tools; the CLI forwards interrupt/termination signals to the same cleanup and leaves the previous record intact.

#### Running one criterion from a harness

Three flags let a harness drive a single check without a wrapper script:

- `--dir <path>` runs the commands in that directory instead of the project's configured path. The path is used as given; it must already exist and be a directory, or the run is a usage error before any command executes.
- `--criterion <n>` runs and reports only criterion `n`, counted from 1 in the order the criteria appear in the section — the same order `--json` reports them in. An `n` outside `1..count` is a usage error naming the count, and nothing runs. Without `--no-record`, the recorded `## Test Results` section is replaced by that one criterion's result, so a harness running criteria one at a time pairs the two flags.
- `--no-record` skips the write-back, so the ticket's `## Test Results` section is left exactly as it was.

The three are independent and compose: any combination behaves as each one does alone.

With `--criterion`, the exit code grades that one criterion: `0` it passed, `1` it failed, `20` it was refused, has no `verify:` line or waits on a person (`test:`). `20` is weft's anchor-stage convention — "graded and refused, do not relaunch" — adopted rather than invented, so one documented integer replaces a wrapper script per harness. An unverified or waiting criterion is not a pass: it never ran, so it exits `20` alongside a refusal rather than `0`. Without `--criterion` the exit code is unchanged: `0`, or `1` on any failure or refusal across the whole run. A usage error — a `--dir` that is not an existing directory, a `--criterion` out of range — exits `1` like any other `tk` error, before anything runs.

`--check` asks, before any work is spent, whether a criterion could be graded at all. With `--criterion <n>` it loads the same policy and makes the same refusal decision a real run makes — the command does not tokenize, the project's `verify_timeout` cannot be read, or its program is not in `verify_allow` — then stops: nothing is executed and nothing is recorded. It reports `runnable` and exits `0`, or `refused` with the output a real run would give, `waiting` for a criterion a person checks or `unverified` for one with no `verify:` line, and exits `20` for all three. `runnable` means only that the run would not be refused; it says nothing about whether the command passes. `--check` without `--criterion` is a usage error. A runnable criterion also reports the argv a run would exec — `argv` under `--json`, an `argv:` line otherwise — with any `--launcher` prefix included.

`--launcher <word>` execs each command through an argv prefix the caller supplies, one word per use, so a harness can run the command as another user while tk keeps reading the store and `verify_allow` as itself:

```bash
tk verify 5c4 --criterion 1 --no-record --launcher sudo --launcher=-n --launcher=-u --launcher weftagent1 \
  --launcher=-H --launcher /usr/bin/env --launcher=-i --launcher PATH=/usr/bin:/bin
```

The command runs as the prefix followed by its own argv; without the flag the argv is unchanged. A word may start with `-`, as `--launcher -n` or `--launcher=-n`; an empty word is a usage error before anything runs. The prefix is trusted the way `--dir` is and checked against nothing, while `verify_allow` is still checked against the criterion's own program, so a criterion refused without a prefix is refused identically with one and the launcher never starts. It is a command-line flag only: `ticket_verify` has no argument for it, and nothing reads it from a ticket or any config. On timeout or cancellation tk sends SIGTERM to the launcher's process group — sudo relays it to the command, which runs as a user tk cannot signal — then SIGKILL 2s later; an unprefixed command's group still gets SIGKILL at once. A process that leaves the launcher's group, or one the launcher does not relay to, is beyond both signals. That sequence was checked on macOS with a real `sudo -n -u <agent user>` prefix; Linux sudo relays SIGTERM the same way, but there it is reasoned about rather than tested.

```bash
tk verify 5c4 --dir /path/to/worktree --criterion 1 --no-record
```

`--criterion`, `--no-record` and `--launcher` are CLI-only, and the `ticket_verify` MCP tool's `dir` is narrower than `--dir`: an MCP caller's arguments are shaped by ticket content, and a sandboxed client with no shell of its own must not gain reach it does not otherwise have, so the tool accepts only the configured checkout, a further one your local config names in `verify_checkouts`, or a linked worktree of either, and refuses everything else (see above). A CLI caller already has a shell and can run anything in any directory, so `--dir` is used as given and widens nothing for it. The MCP tool always records. `verify_allow` is still read from `~/.ticket/config.yaml` alone — no flag or argument widens it, neither `--dir` nor `dir` relocates where it is read from, and `TK_STORE_ROOT` does not move it either.

#### What may run

A verify command is content: agents write ticket bodies, and bodies replicate to every machine over the shared store's git remote. Two rules keep that content from becoming code execution.

**No shell.** The command is split into arguments on whitespace — single and double quotes group an argument, so `-run 'TestA|TestB'` survives whole — and then exec'd directly. Nothing is expanded and nothing is interpreted: `;`, `|`, `&&`, `$(...)`, backticks, `*` and `~` are literal characters handed to the program as part of an argument. `go test ./...; rm -rf ~` runs `go` with the arguments `test`, `./...;`, `rm`, `-rf`, `~` — `go` rejects the nonsense arguments, and nothing is deleted.

A line written for a shell therefore never does what it says. `tk create` and the `ticket_create` MCP tool report a `verify:` line carrying `&&`, `||`, `|`, `;`, `$(`, a `!` in command position (first, or first after a separator — `test ! -f x` is not reported, since `test` takes that `!` itself) or a token-leading `~` outside quotes when the ticket is written, as do `ticket_edit` calls and `tk edit` runs that write a description or acceptance value (`-d`/`--acceptance` on the CLI) — the CLI on stderr, the tools in `shell_syntax_warning`, naming each such command and its constructs. Detection uses the same quote rule as the split above, so a quoted `bash -c 'a && b | c'` argument, whose shell logic runs in the shell `bash` starts, is not reported. It is a report and not a refusal, so editing an older ticket that carries such a line never fails. When such a line is refused at verify time because its first word is not in `verify_allow` — `cd x && true`, say — the refusal names the shell syntax as the cause rather than advising that word onto the list, since allow-listing it would only exec it with the syntax as literal arguments.

**Allow-list.** The program — the first word — must exactly match an entry in `verify_allow` in your machine-local `~/.ticket/config.yaml`. Matching is exact string equality, not by basename, so an entry of `go` does not admit `/tmp/evil/go`. Anything else is `refused`: it never runs, and the refusal names the command and how to permit it — or, for a command carrying shell syntax outside quotes, names that syntax as the cause instead.

An entry names a lookup, not a fixed file: a bare `go` resolves through tk's `PATH` when the command is exec'd, and a relative entry such as `./scripts/check.sh` resolves against the project directory the command runs in — the same working tree your agents write to. Use an absolute path to pin a specific binary.

```yaml
# ~/.ticket/config.yaml
verify_allow:
  - go
  - make
  - ./scripts/check.sh
```

Three spellings, and only the first one grants anything:

- **Key absent** — the list defaults to `go`, `make`, `cargo`, `pytest`.
- **`verify_allow: []`** — refuses everything.
- **`verify_allow:` with no value** — also refuses everything. YAML reads a valueless key as null, but tk treats writing the key at all as intent to refuse, so locking a machine down this way does not quietly hand the defaults back.

A `~/.ticket/config.yaml` that cannot be parsed refuses everything too — a half-written or conflicted config never restores the defaults over a list you had narrowed.

**What listing a program actually grants.** An entry is not a claim that the program is safe. It trusts whoever can write a verify line with everything that program can do, including the forms that run code from outside your repo:

- `go run example.com/attacker/x@latest` and `go install pkg@version` fetch and execute a remote module, ignoring the checked-out repo entirely.
- `cargo install <crate>` fetches a remote crate and executes its `build.rs` at build time — the direct analogue of `go install`.
- `make -f /path/to/anything` and `make -C <dir>` run recipes from a file the command line names rather than the repo's Makefile.

They are in the default, because `go test` is the point of the feature and cannot be dropped over them. What the default buys you is that a verify line cannot name an arbitrary program — not that the listed ones are confined to the repo. Shells and interpreters are left out because they remove even that while buying nothing back: `sh -c '<anything>'` or `python3 -c '<anything>'` runs whatever string the ticket supplied.

`swift` is left out on that rule, not as a build driver: `swift -e '<code>'` runs arbitrary Swift with the full standard library, the same unconditional reach that keeps `sh` and `python3` out — and unlike `go run pkg@version` it needs no remote module and no network. A Swift project gets `swift test` back by adding `swift` to `verify_allow`, accepting that a verify line can then run any Swift the ticket names.

`npm`, `pnpm` and `yarn` are left out for the same reason — `npm exec <pkg>`, `pnpm dlx` and `yarn dlx` fetch and run an arbitrary package off the registry as a documented feature. A JS project that adds one back is opting into a verify line being able to run any published package, which may well be an acceptable trade in a repo whose `npm test` already runs whatever `package.json` says. Add it deliberately, not by default.

The list is read from `~/.ticket/config.yaml` alone. `verify_allow` in the shared `<central_root>/config.yaml` is ignored, because that file syncs over the same remote that would carry a hostile command — one push would otherwise plant the command and widen the list that should refuse it. There is no flag, no MCP argument and no ticket field that grants permission — `implementation` only picks which of your registered checkouts the commands run in: **an agent can run what you have already allowed, and can authorize nothing further.** Only you, editing your own machine's config file, widen the list.

**Timeout.** Each command is bounded by `verify_timeout` under the project in your machine-local `~/.ticket/config.yaml`, beside its `path`: a Go duration such as `300s` or `5m`, defaulting to 120s when the key is absent. It is read from that file alone — a `verify_timeout` in the shared `<central_root>/config.yaml` is ignored, and no flag, MCP argument or ticket field sets it — because the bound is a property of your machine and its suite, while a ticket replicates to every machine that syncs the store. A value that does not parse as a positive duration refuses every verify command in that project, naming the key and the value: a typo fails closed rather than silently restoring the 120s the project moved away from.

Both `verify_allow` and `verify_timeout` are read at the start of each verify run rather than at process start, so an edit to `~/.ticket/config.yaml` is picked up by an already-running `tk serve` on its next call — no restart. The exception is a `tk serve` process older than the build that introduced a setting: a binary that predates `verify_timeout` cannot honour it however current the file is, and applies the 120s it was built with, so restart the server after upgrading tk. A timed-out command's output says which of the two it was, naming the bound as the project's `verify_timeout` or as the default.

A refusal is reported as `refused`, never as a failure, and counted separately in the summary and the recorded results — a criterion that never ran is not a criterion that disagreed. Control characters — C0/C1, DEL and the Unicode format characters, including the bidi overrides — are stripped from the criterion text, its command, its `test:` text and its unverifiable reason before they are printed or recorded, so an escape planted anywhere in a ticket's acceptance criteria cannot repaint the terminal you are reading the verdict on, nor replay on every later `tk show`. Tabs survive, being ordinary in a markdown bullet and harmless on a terminal. The stripping covers the criterion and its lines, and not a command's own output: that is printed as the program emitted it, so coloured test output stays readable.

### Filter Flags

```
--status X        Filter by status (backlog, ready, open, testing, done, closed)
--all             Include done and closed, which the default hides
-t, --type X      bug | feature | epic
-P, --priority X  0 (critical) through 4 (backlog)
-T, --tag X       Filter by tag
--field key=val   Filter by extra field (substring match)
--parent X        Children of epic X (qualified project/id, or bare in the
                  selected project); membership is global, the listing is
                  the selected project's
--all-projects    Every namespace in the central store, IDs qualified;
                  conflicts with --project
--group-by X      Group by: workflow | type | priority
--flat            Flat list (no grouping)
```

A default `tk ls` lists live work only — `done` and `closed` are hidden, so finished tickets do not bury the rows you are scanning for. A `testing` ticket is not finished and is listed, in a group of its own after `open`. Reach them with `--status done` / `--status closed`, or with `--all`, which shows the whole board in one listing (`--status` only ever shows one status at a time). Since an epic reads the status its children imply, a finished epic drops out of the default listing along with its children.

### Extra Fields

Tickets support arbitrary custom key/value metadata via `--set`:

```bash
tk create "Deploy config" --set env=production --set region=us-east
tk edit <id> --set env=staging        # update
tk edit <id> --set env=               # remove
```

A value is one line of printable ASCII, punctuation included, so a timestamp or a JSON object is stored as given.

Extra fields appear in `tk show` output and, flattened to the top level, in `tk query` JSONL and MCP responses.

Filter the list by an extra field with substring matching:

```bash
tk ls --field env=prod        # matches env=production
```

### Outputs

A ticket records what it produced in an `outputs` frontmatter block — the handoff for downstream tickets:

```yaml
outputs:
  branch: add-outputs-1234
  commit: 31fc605
  artifact: dist/tk
```

Keys are freeform (letters, digits, hyphens, underscores); `branch` and `commit` are the well-known ones. Values are written as plain unquoted YAML scalars, so YAML indicator characters and surrounding whitespace are rejected. Set them with `--output` on `tk edit`, or the `outputs` argument on the `ticket_edit` MCP tool:

```bash
tk edit <id> --output artifact=dist/tk --output commit=31fc605
tk edit <id> --output artifact=            # remove
```

Outputs are populated automatically when a ticket lands: the commit watcher records the closing commit's SHA and branch on auto-close, `land` records the commit it names, and marking a ticket `testing` or `done` from anywhere (CLI or MCP) copies its `branch` field. Existing values are not overwritten, so anything set by hand wins, with two exceptions: `land` sets `commit` whatever it held, and the watcher replaces a `commit` the ticket's last test was of, so a ticket that failed and landed again does not go on naming the commit that failed. Neither touches `branch`, which keeps the value already recorded. A derived value that would not serialize cleanly is dropped rather than written.

`tk show` renders them as an `## Outputs` section, and they appear under `outputs` in `tk query` JSONL and MCP responses.

### Attachments

A ticket references up to two pictures hosted elsewhere, such as in Folio: a `before` picture, which the ticket started from, and an `after` picture, which the run captured. Each is an id, a role and an https link; the ticket holds no image bytes. There is one per role, so attaching another with the same role replaces it:

```bash
tk attach <id> --role before --attachment-id 9f2c --link https://folio.example/api/images/9f2c
tk detach <id> --role before
```

The `ticket_attach` MCP tool does the same with `action` (`add` or `remove`), `role`, `attachment_id` and `link`. Removing one the ticket does not hold is not an error. A role other than `before` or `after` is refused, and so is a link that is not an https URL in printable ASCII, or that ends in a colon. The id is letters, digits, `.`, `_` and `-`, starting with a letter or digit.

`attachments` — each an `id`, `role` and `link`, before then after, absent when there are none — is in `ticket_show` (`metadata_only` included) and every other tool that returns a ticket, in `ticket_list` and every other listing row, and in `tk query` and `tk frontier --json`. `tk show` prints the stored form. A moved ticket's copy keeps them.

They are stored one frontmatter key per role, `attachment-before: <id> <link>` and `attachment-after: <id> <link>`, so a tk released before they existed keeps them as extra fields when it writes the ticket, and shows them as such. `attachment-before`, `attachment-after` and `attachments` are reserved names and cannot be extra fields. A stored value that is not a valid attachment is served as an extra field under its own key; `tk attach` replaces it and `tk detach` removes it.

### Claims

A claim says who is working a ticket right now: an owner label, the machine that took it, when, and when it expires. A status cannot say it — `open` reads the same whether its writer set it a minute ago or exited yesterday — and a process check cannot either, since the store is exchanged between machines by git. An expiry can:

```bash
tk claim <id> --owner work-session-41            # a 2h lease
tk claim <id> --owner work-session-41 --ttl 30m  # renews it, 30m from now
tk release <id> --owner work-session-41
```

The MCP tools are `ticket_claim` (`id`, `owner`, `ttl` as a Go duration such as `90m`, `takeover`) and `ticket_release` (`id`, `owner`).

- **Liveness.** A claim is live while now is before its `expires`; there is nothing else to it. A claim whose owner died stops counting by itself when it expires, and needs no release.
- **Claiming.** The owner's own live claim is renewed: `expires` moves to the new lease and `claimed_at` stays. Another owner's live claim refuses the claim with the stable prefix `claim conflict:`, naming that owner, its machine and its expiry, and leaves the ticket unchanged; `--takeover` (`takeover: true`) replaces it. An expired claim is replaced whoever held it. Either replacement reports the claim it replaced (`replaced`). The decision and the write are one read-modify-write under the ticket's lock, so two claims racing on one machine cannot both succeed; two machines claiming between syncs meet as a merge conflict on the `claim` line.
- **Releasing.** `tk release` clears the named owner's claim, live or expired. Another owner's live claim refuses it with `claim conflict:`. No claim, or another owner's expired one, is nothing to release: the ticket is left unwritten.
- **Advisory.** Nothing else is refused on a claimed ticket: edits, notes, status changes and actions land as before. `ticket_ready`, `ticket_frontier` and `tk frontier` leave out a ticket under a live claim and list it again once the claim expires or is released. Moving a ticket to `done` or `closed`, by any path, clears its claim.

`claim` — `owner`, `machine`, `claimed_at`, `expires` (RFC 3339 UTC) and `live`, whether it holds at the read — is in `ticket_show` and every other tool that returns a ticket, in `ticket_list` and every other listing row, and in `tk query` and `tk frontier --json`; it is absent when there is none. `tk show` prints the stored line marked `# live` or `# expired`.

It is stored as one frontmatter key, `claim: <owner> <machine> <claimed-at> <expires>`, so a tk released before claims existed keeps it as an extra field when it writes the ticket. The owner is letters, digits, `.`, `_`, `-`, `:`, `@` and `/`, starting with a letter or digit, and so must the machine's host name be. `claim` is a reserved name and cannot be an extra field. A stored value that is not a valid claim is none; `tk claim` replaces it.

### Timestamps

`tk query` JSONL and the MCP ticket shapes (`ticket_list`, `ticket_show` and the other list tools) carry three RFC 3339 UTC times: `created`; `updated`, the ticket's last write; and `closed`, the time it entered `done` or `closed` — present only while the ticket is in one of those statuses. An epic's `closed` is its completion date as described under epics: its last child's finish, or for an abandoned epic the abandon.

There is no backfill. A ticket last written before tk recorded `updated` carries no `updated` key until its next write. Only a write that moves a ticket into `done` or `closed` dates its finish, so one that finished before tk recorded `completed` carries no `closed` key through later notes, retitles and other edits, or through `tk init` migrating it from a repo's `.tickets/`, until it is reopened and finished again; an epic abandoned before tk recorded `abandoned-at` carries no `closed` until it is set `closed` again. None of these is synthesized from file mtime, git history, a child's date or the time of an unrelated edit. An absent key means unknown, never the zero time. Since extra fields share the top level of that JSON, `closed` is a reserved name and cannot be used as one.

### Body Fields

`tk query` JSONL carries a ticket's body as `description`, `design`, `acceptance_criteria`, `test_results` and `notes` (each note a `timestamp` and `text`, oldest first), so a consumer reads it from structured fields rather than parsing `tk show`. These are the fields `ticket_show` carries, under the same keys and read through the same split; `ticket_show` trims `notes` to the newest 20 by default, and `tk query` carries them all. An empty section's key is omitted. `ticket_list` and `tk frontier --json` rows are metadata only and carry none of them.

That set is fixed: no other `## ` heading becomes a field, since a heading is free text that could collide with a real key. The section headings match on prefix, so `## Design Notes` opens `design`, `## Test Results Summary` opens `test_results` and `## Acceptance Notes` opens `acceptance_criteria`, and the heading line itself is in no field. Any other heading stays in the text of the section it follows, so a heading in the description stays in `description`, except that it closes the acceptance section.

Repeated `design` or `test_results` blocks are joined in body order with a blank line between, as acceptance blocks are. The write matches that read: `ticket_edit` or `tk edit --design` / `--test-results` on either section, and a `ticket_verify` or `tk verify` record on `test_results`, replaces every block under one heading where the first was, leaving whatever sat between them in place, so writing back the value read reproduces it.

An exact `## Notes` line is text like any other heading, so it stays in the section it follows, and a description edit replaces it with the rest of the description. The exception is the line that opens the notes: the first one whose next non-blank line is a note timestamp, such as `**2026-02-22T01:15:50Z**`. Written into a description, such a line moves what is below it out of the description: it is note text from there to the end of the file, a section heading included, so a section below it is not read as one.

Text reaches no field of either surface in two cases:

- After a heading that closes the acceptance section, up to the next design, acceptance or test results heading.
- From an exact `## Review Log` line up to the next exact `## Notes` line, or to the end of the file if none follows. This is the legacy section `tk audit` reports, and the next write drops it, so a section below that line is not read as one. The same line inside a note is that note's text.

### Bulk Operations

Move all ready tickets to backlog:

```bash
tk query '.status == "ready"' | jq -r '.id' | xargs -I{} tk edit {} --status backlog
```

Partial ID matching: `tk show 5c4` matches `nw-5c46`.

### Moving Tickets Between Repos

```bash
tk move <id> other-repo               # one isolated leaf, by project name
tk move <id> ~/code/other-repo        # the same, by the project's checkout
tk move <id> _root                    # to Root, for work with no repository
```

The target's shape says which form it is, and neither form falls back to the other. With no path separator it is a project name, which has to be registered, whether or not this machine has a checkout of it; a bare name is never joined onto the working directory, so `tk move <id> loom` means the project even beside a directory called `loom`, and that directory is written `./loom`. The one bare name that is not a registered project is `_root`, which is [Root](#namespaces-root-and-the-catalog): the move is refused, as a create there is, until the catalog requires `root-namespace`, and a directory of that name is written `./_root`. With a separator, or as `.` or `..`, it is a path, which has to be a directory and the exact checkout the config records for a project, symlinks resolved. A path that does not exist is refused, and so is one that owns no store, whatever its basename or git remote happens to name — no store is created for it, since a directory nothing else reads would orphan whatever landed there. A subdirectory or linked worktree of a checkout owns nothing, so name the project instead. A project that has a central directory and a config entry naming that path, but is not registered `store: central`, is reachable by path only and is warned about by name: the move lands there, but nothing else writes to it. A target that resolves to the store the ticket already lives in is refused by project name and nothing is written — the move would rename the ticket rather than move it, giving it a new ID and closing the one other tickets and commit messages reference. Re-parenting a ticket within its project is `tk edit --parent`.

The ticket is created in the destination with a new ID in that project's namespace, and the original is closed rather than deleted, so it is hidden from a default `tk ls` — list moved tickets with `tk ls --status=closed`. A move is copy-and-close, not reassignment, so only an isolated leaf moves: a ticket with a `parent`, `deps` or `links`, one that any other ticket names as its parent, dep or link, and any epic are refused before anything is written, naming the relationship — the copy would leave those references pointing at a closed copy, or strip them, and a blocker that reads satisfied while its replacement is unfinished corrupts the plan. `-r`/`--recursive` is refused on the same grounds. The move also needs the whole store read: an unreadable file anywhere in it could be a ticket naming the one that is moving. The move is not atomic: the destination copy is written first, and a failure closing the source names the orphaned copy.

### Git Sync

`tk serve` automatically commits and pushes ticket changes every 5 seconds. For manual sync:

```bash
tk sync
```

Sync pushes the commit it inspected, by ID, to the branch's upstream remote and branch by name — never a bare `git push`, so `push.default` decides nothing and a commit made while a push is out does not go with it. A branch with no upstream is not pushed: each cycle reports its unpushed ticket commits with `set one with git push -u`. Nor is a branch whose push remote (`branch.<name>.pushRemote`, else `remote.pushDefault`) is not the remote it tracks: the sync is reported as pending, naming both remotes, until the branch is pushed by hand or its push remote is pointed at the tracked one. If a push conflict occurs, tk fetches and rebases onto the upstream (`git rebase --autostash @{u}`), inspects the rebased tip again and pushes it. A push that times out is reported as `git push timed out` and left for the next cycle, with no rebase. If rebase fails, sync is blocked and a `.tk-sync-blocked` marker is written. Resolve the conflict manually, then sync resumes on the next cycle.

A cycle is split around the store lock every ticket write takes. The fetches and the pushes run outside it — the network half never holds the store. The rebase onto the fetched upstream, the guards, staging and the commit run under it, exclusively, so no writer lands a ticket mid-rebase or mid-commit and no reader snapshots a half-applied merge. A lock that cannot be taken skips the cycle with `sync skipped: store lock: …` and no marker — a stuck writer is transient. A rebase that moved HEAD is followed by a read of the merged store: a namespace or file it cannot read, or a ticket whose parent the graph refuses, is reported as `sync: merged store has N diagnostic(s) and M invalid relationship(s); epics cannot certify completion and affected leaves are not runnable — run tk audit`. It is a report, not a block — the commit and push still land, and the snapshot already keeps such an epic from reading done and such a leaf out of the frontier — so sync never claims a clean success over a merge the graph refuses.

A store root nested inside a repo tk does not own is the exception: there the rebase would stash that repo owner's whole uncommitted worktree and rebase their current branch, so tk refuses it and blocks with a marker naming the repository instead. The refusal is on the rebase alone — commits are never gated by the nested topology, so the store keeps publishing on every cycle where the enclosing branch is not behind its upstream and carries no commit outside the store. A push publishes the whole branch, so while it carries the owner's own unpushed commits no cycle pushes — one that committed a ticket edit included — and the sync is reported as pending until the owner pushes the branch. Once it *is* behind, the cycle stops at the marker: nothing of the store's is committed or pushed until the divergence is reconciled by hand in the enclosing repository, and the cycle after that clears the marker and resumes.

### Commit Journal

`tk watch` — and the same loop inside `tk serve` and `tk server` — reads each registered project's pushed git history and appends one line per commit that names a ticket to `~/.ticket/state/<project>/commits.jsonl`. A commit names a ticket with a bracket ref in its message: `[<id>]` links the commit to the ticket, and `Closes:` or `Fixes:` before the ref also lands the ticket: `testing` when it has a `test:` criterion, otherwise `done` (see [Statuses](#statuses)). Both the bare `[slug-hash]` and the namespaced `[project/slug-hash]` form the central store hands agents are matched; a ref naming the project being journalled is recorded under its bare ID, and one naming another project is left for that project to resolve. A commit closes tickets in its own project only: a `Closes:` ref naming another project's ticket, or a Root ticket (`_root/…`, which has no repository), is journalled as named and the close is warned and skipped — never resolved against the store.

Two per-project flags in the shared config decide it: `auto_link` writes the journal entries, `auto_close` performs the auto-close. `tk init` sets both to `true` when it registers a new project (a config entry without `store: central` counts as new; re-running it for a registered project keeps the pair the project already has), and a project registered before that — the flags were hardcoded to `false` — is flipped to `true` once, the first time a watcher opens the store. The flip touches only projects with *both* flags off, since a mixed pair is a deliberate link-only or close-only choice; it runs once ever, recorded as `journal_defaults_migrated: true` in `<central_root>/config.yaml`, so turning journaling off afterwards sticks. Both flags stay written out per project, so either can be edited back.

`tk watch status` lists every project with its flags, and the watcher logs the same summary at startup and whenever a config reload changes it — a watcher that runs but journals nothing says so.

A commit lands only once it is pushed. In a checkout with a remote, each cycle fetches (remote-tracking refs only; the working tree and the local branch are never touched) and walks the checked-out branch's upstream rather than `HEAD`, so a commit pushed from another machine lands while this checkout is behind, and a local commit lands when it is pushed. A failed fetch is a warning and the cycle walks the upstream as last fetched; a branch whose upstream is not on a remote (none, or a local branch) lands nothing and says so, as does a checkout whose remotes cannot be listed; a checkout with no remote walks `HEAD`. Each commit is journalled and landed once, across restarts. `tk recompute` rebuilds the journal from the same history, the upstream as last fetched: it does not fetch, so a commit pushed since the last fetch is left for the next cycle to journal and land; where there is no such history it fails and leaves the journal as it was. Fetches and pushes never prompt for credentials and are killed after a minute.

One process per machine runs the sync and journal cycles: whichever `tk server`, non-hosted `tk serve` or `tk watch run` holds the flock on `~/.ticket/state/maintenance.lock`, which carries its pid. The others tick on the same interval, run nothing, and take over when the holder exits, so `tk watch run` also syncs the central store while it holds it. The holder records its sync status beside the lock in `maintenance-sync.json`, which a `tk server` that does not hold it reports and the next holder carries on.

### Mutation Log

Every ticket change is appended to `~/.ticket/state/<project>/mutations.jsonl`, a sibling of the commit journal: one JSON line carrying `timestamp`, `ticket_id`, `operation` (`create`, `edit`, `add-note`, `dep`, `link`, `delete`, `move`), `source` and `fields_changed`. It is the trail git history cannot give — a ticket changes far more often than the store is committed.

`source` names the writer: `TK_SOURCE` wins wherever it is set, otherwise each surface supplies its own default — the MCP client name from the handshake, or a write tool's explicit `source` argument; `watch` for the journal watcher's auto-closes; `human` for the CLI. It is declared by the writer and not authenticated: the log records which cooperating tool wrote a change, not proof of who did.

### Observer actions

A scheduled observer — a check that runs against a ticket's work after the fact and files what it finds — has to attach evidence, reopen, release or finish a ticket or file a discovery without duplicating the work on a retry or overwriting a decision made in between. Separate `ticket_show`, `ticket_add_note` and `ticket_edit` calls cannot promise either across a lost response or an intervening writer, so tk exposes a narrow action protocol over MCP (`ticket_apply_action`, `ticket_discover`), the CLI (`tk land`, `tk pass`, `tk fail`, `tk retest`, `tk mark`, `tk unmark`) and the library (`ticket.ApplyAction`, `ticket.CreateDiscovery`), on the same per-ticket lock and store lock every other write takes. It is an explicit action protocol, not an authentication system: `source` is a declared label attributing a write to a cooperating tool, recorded on the receipt and in the mutation log, and it does not authenticate a human or anything else.

**Precondition.** `ticket_show` reports `precondition` (`Ticket.Precondition()` in Go): an opaque token identifying the state the ticket was read at. It is compared exactly and nothing is derived from it — do not parse it, and do not assume it is a hash. An action carrying a precondition lands only if the ticket is still in that state; otherwise it is refused with `precondition conflict:` and the ticket is left unchanged, so the caller re-reads and decides again. An empty precondition makes no claim, and the action lands on whatever the ticket holds. `ticket_edit` takes the same optional `precondition` and refuses a stale one the same way, writing nothing. The token covers the ticket's own file: an epic's status is derived from its children at read time, so a child reopening moves the epic's status without moving the epic's token.

**Receipt.** Every action records a receipt in the ticket file's `actions` block — `id`, `kind` (`apply` or `discover`), `digest`, `source`, `at`, `outcome`, and on a `land` the `commit` it recorded — alongside the note and the status change it made, in the same temp-file-and-rename write, so no partial action can persist: either the note, the transition and the receipt all landed or none did. The block is append-only (a write that drops or rewrites a receipt is refused; a file whose block cannot be read as written — a row missing a field, or a row count that does not match — is refused on read; and a file that carries receipts but cannot be read as a ticket, for that reason or for a fault in any other field, refuses every write over it, including a version-less `Update` of a rebuilt ticket, until the file is repaired by hand), replicates with the ticket through `tk sync`, and survives a restart of whatever wrote it. `outcome` is the status the ticket held after an apply, or the ID a discovery created. A moved ticket's copy carries no receipts: an action ID names the source ticket, and a finding key is scoped to the source project. `tk query` carries the receipts as `actions`, oldest first, each its `id`, `kind`, `at`, `outcome`, `commit` (on a land) and `source` but not the `digest`, and omits the key on a ticket with none, so a consumer reads them through tk rather than from the file: `tk query --all-projects 'any(.actions[]?; .id | startswith("work-land-"))'` lists the tickets landed under a `work-land-` receipt.

**Replay.** `action_id` is the caller's stable identity for one action. The same ID sent again with the same note, transition, commit and checks — after a lost response, a retry, or a restart — returns the recorded receipt with `replayed: true` and writes nothing, whatever the ticket's state or the precondition says by then: the recorded outcome is the answer. The same ID with different content is refused with `action conflict:`; a different action needs its own ID.

**Transitions.** The permitted set is `reopen`, `release`, `finish`, `land`, `pass`, `fail`, `retest`, `mark` and `unmark`, and every one is refused on an epic, since an epic's status is derived from its children. `reopen` sets the status to `open` (clearing `completed`); on a ticket already open it is a no-op that still records its receipt. `release` lets go of a ticket parked on an outside event once it occurred: it removes the `waiting_on` field and moves a `backlog` ticket to `ready`, leaving any other status unchanged, so the ticket shows up in `ticket_ready` and `ticket_frontier` with no other edit; on a ticket with no `waiting_on`, or one that is blank, it is refused, and a replay of a release already applied still answers with its receipt. `finish` is an observer's word that the event a generic ticket is parked on has happened: it removes `waiting_on` and sets the status to `done`, stamping `completed`, so no person has to mark a step nobody does; it is refused on a coding ticket, which finishes by landing, on a ticket with no or a blank `waiting_on`, and on one already `done` or `closed`. `land` takes `commit`, the full 40- or 64-character hash, sets the status to `testing` or `done` by the rule in [Statuses](#statuses), and sets `outputs.commit` in place of any earlier value; the receipt names the commit, so a watch cycle on a machine with no journal does not replay the landing once a later one has replaced it. `pass` moves a `testing` ticket to `done` and `fail` moves it to `ready`; each records a test, returned as `last_test`. A `fail` takes `checks`, the failed criteria's 1-based indexes among the `test:` criteria in parse order — at least one, each once, none past the last — and its note is kept on the test as well as in the notes. Both are refused on a ticket that is not in `testing`. `retest` undoes the last pass or fail: it removes that test's record and returns the ticket to `testing`. It is refused when no test stands, when the ticket no longer holds the status the test left (`done` after a pass, `ready` after a fail), and when `outputs.commit` is no longer the commit that was tested, so a later landing is not undone by an earlier test. `mark` takes `mark`, the result — `done` sets the status to `done`, `not_needed` to `closed`, and `failed` leaves it as it is — and records it with the note, the declared source, the host name and the status before it, returned as `last_mark`; it is refused on a ticket that is not generic. `unmark` removes the last mark and restores the status before it, and is refused when no mark stands or the ticket no longer holds the status that mark left. `commit` with any transition but `land`, `checks` with any but `fail`, and `mark` with any but `mark`, are refused as malformed. A transition outside the set, or one that does not apply to the ticket, is refused with `transition not permitted:`; a replay of one already applied still answers with its receipt. Status changes outside that set stay `ticket_edit`'s.

**Discovery.** `ticket_discover` takes `ticket_create`'s destination (`project`, `repo` or the default project) and content arguments plus a required `finding_key`, scoped to the destination project — the same key in another project is a different finding. Under the exclusive store lock the project is scanned for a `discover` receipt under the key: found with the same content (title, description, design, acceptance, type, priority, parent and tags, digested exactly), that ticket comes back with `replayed: true` and nothing is created — concurrent and retried calls therefore yield one ticket, and every caller gets its ID; found with other content, the call is refused with `action conflict:` naming the existing ticket and nothing is created; found on more than one ticket, the call is refused with `action conflict:` naming every claimant and nothing is created (see Limits). This is exact-key deduplication: a finding that describes a problem an existing ticket already tracks in other words is a semantic duplicate, and searching for those (`ticket_search`) stays the caller's job. A project with a file that cannot be read as a ticket refuses discoveries until the file is repaired, since that file could be the one holding the key.

**Error prefixes.** The three refusals a caller has to tell apart carry stable prefixes on the error text: `precondition conflict:` (re-read the ticket and decide again), `action conflict:` (the ID or key was used for other content — a caller bug, not a retry), `transition not permitted:`. Every other failure is framed as `failed to apply action:` or `failed to create discovery:`. In Go the same three are `ticket.ErrConflict`, `ticket.ErrActionConflict` and `ticket.ErrTransitionNotPermitted`, matched with `errors.Is`.

**Limits.** The writer boundary is one machine: the per-ticket flock and the exclusive store lock serialise every tk process on a host, and the guarantees above are stated within it. Between machines the store is exchanged by git commits. Two machines applying one action ID to one ticket both append to that ticket's `actions` block, which surfaces as a merge conflict resolved by hand — the same statement the verdict ledger makes. Two machines discovering one finding key each create their own file, and separate files merge cleanly: the synced project then holds two tickets under the key, and `ticket_discover` refuses the key as ambiguous, naming both, rather than answering with either — an operator keeps one and removes the receipt from the other. A `Store` implementation outside the package cannot hold a lock across the replay check and the write, and both entry points refuse it rather than fall back to a retry loop that could apply an action twice. The protocol changes nothing about the ordinary tools: `ticket_edit`, `ticket_add_note` and `ticket_create` behave as before over a ticket carrying receipts, and the commit journal and links are untouched.

### Multi-Project Serving

`tk serve` starts the MCP server with a `MultiStore` that serves all projects from the central ticket store. Ticket IDs are namespaced as `project/ticket-id`.

**Default project scoping:**
- When run from inside a project repo, tools default to that project's tickets
- When run outside any repo, tools return tickets from all projects
- The `project` parameter on `ticket_list`, `ticket_frontier`, `ticket_search`, `ticket_ready`, `ticket_blocked`, `ticket_inbox` and `ticket_create` overrides the default; `all_projects=true` on the listing tools sets the default aside and lists every namespace (passing both is refused)

Other tools (`ticket_show`, `ticket_edit`, etc.) accept namespaced IDs directly — pass `forge/my-ticket-1234` to operate on a specific project's ticket.

#### The graph service (`tk server`)

Open `/` on the running service to use [Weaver](docs/weaver/README.md). Enter
a configured client token. Once it works, the browser saves it in localStorage for this
server, so a reload or a new tab opens signed in. **Disconnect** in Settings removes it and
any saved Shuttle token, and a token the server refuses is removed too. A tab already open
elsewhere keeps working until it reloads. Anyone using the unlocked browser profile can read
the saved tokens. Changing the server URL opens Weaver at that origin, which asks for its own
token. The tokens saved for this server stay for your return.
The app ships in the binary and needs no separate frontend server or build step.

Inbox lists job questions, tests, report proposals and grooming decisions, one per ticket.
Unresolved answers come first, then priority, decision type and the longest wait. **Later**
moves a decision to the end until its ticket changes. Open the exact job or ticket from a
decision and use Back to return to the same filters, order and place. Answering a parked job
and reviewing a report need Shuttle, below. Projects shows status counts,
the frontier and seven-day velocity. Pin the namespaces to include in your workspace.
Drag cards or rail entries to reorder them within or between named groups. The handle
also opens move, size and archive controls. Restore an archived project in **Manage
projects** and pin it to select it again. These choices stay in this browser.

Choose **New ticket** to file a backlog item in a selected project or Root. The pencil
in ticket details opens the editor. Review competing changes before saving a merged
draft. **Keep in backlog** and **Acknowledge** dismiss the current revision from this
browser's Inbox. **Mark ready** updates the ticket. It does not start a run.

Use **Test** to search waiting tickets by title, ID or manual instructions. Choose
Pass or Fail for each step. A pass needs every step checked, and a failure needs
a note and at least one failed step. If delivery is uncertain, Retry reuses the
same action ID. Open the ticket to undo a result while the status and commit agree.

Use **List** or **Kanban** inside Tickets to keep the same selection, project,
search, filters and ordering. Drag a card between columns or use its menu to
move it with the keyboard or a touch screen. Open a title to see details and
use Back to return. Epic status follows membership. Use Test to record a pass
or failure. A concurrent change reloads the current columns and explains the refusal.

**Epics** shows progress for children in selected projects. The epic status
still covers the whole epic. Open the active epic on a large project card or
filter Epics by progress, status or priority. **View members in Tickets**
includes all selected children, even older finished tickets. Only the server's
resolved parent counts toward membership.

**Scratch pad** starts empty. Drag a ticket or ticket ID to its rail entry,
bookmark a ticket in details or use **Add ticket**. Each qualified ticket gets
one editable comment, saved with its order and edit time in this browser for
this server. Comments never become ticket notes. Filtering or hiding a project
keeps saved entries in place. Drag the grip or use Move up and Move down to
adopt the displayed order for matching entries. Removal offers Undo.

Enable Shuttle only on a Ticket server that should offer it, by adding
`--shuttle-url https://shuttle.example` to `tk server`. The value is the
Shuttle HTTP(S) origin without a path. Connect to Ticket first, then open
Settings to enter a separate Shuttle bearer token. Once it works, the browser
saves it with that Shuttle origin. It is removed by **Disconnect Shuttle** or
**Disconnect**, when Shuttle refuses it, and when the server names another
Shuttle origin.
Settings reports the host, version, capabilities, last read and any partial
results. Refresh reloads discovery and the paginated history, questions and
queue. Disconnect Shuttle to keep using Ticket alone.

With Shuttle connected, **Runs** lists jobs, including queued work. **Board**
shows the newest job per ticket under Work, Review, Verify or Land. Open a
job to see earlier attempts, execution evidence and retained output. Available
controls follow Shuttle's capabilities and the run revision. Resume and
answers may queue work. A fresh retry requires confirming the retained
worktree and head. Project cards link to matching history and identify
incomplete cost coverage.

Inbox can then answer a parked job, with optional instructions, and compare a report
with its proposed ticket and earlier rework. Choose **Keep in backlog**, **Rework** or
**Promote**, as the host supports. Corrections to the wording block a plain promotion.
**Apply corrections and promote** sends both in one request. Unsent answers, feedback and
corrections stay in this tab until you reload or disconnect, and their rows are marked.
If the ticket changes first, the draft stays for you to compare with the new revision.
If its decision leaves the Inbox, the ticket shows what you wrote until you discard it.

**Books** requires the `books` capability in Shuttle discovery. Search by
book or phase, review goals and exit criteria, and open a step in Tickets.
Progress uses the selected members of the book's epic, including cross-project
children. Missing documents and revision mismatches are labeled. The Folio
artifact and document revision come from the epic when present.

**Observers** lists questions from the Shuttle notebooks the host serves.
A linked ticket determines the project. With Shuttle connected, open Settings
from any page and use **Notebook projects** to assign unlinked questions to
a selected project. Choices come from the host's notebook index. Assignments
stay in this browser, scoped to the Ticket server and Shuttle host. Open the
source entry for its notebook revision, subject and actions. Missing evidence
and partial notebook reads remain visible.

On a machine with a Loom summary store, `tk server --loom-bin /absolute/path/to/loom`
enables **Sessions** and review evidence in **Runs**. The local Loom executable
must support `sessions`, `session-report` and `run-report`. Ticket clients
can read those reports with their existing bearer token. No connection to
Shuttle is required for Sessions. Workspace search includes sessions in
selected projects. A last event is a timestamp, and the outcome is what the
associated run reported. Review attempts without a confirmed transcript
remain visible. Refresh to reread the reports.

**Activity** combines the latest Ticket timestamps with available Shuttle jobs,
Loom sessions and commits. Choose the last 24 hours, 7 days or 30 days. Select a
bar or use the date range to inspect an interval. Sessions can overlap multiple
bars. The list counts each matching session once. An event at the start belongs
to the interval and one starting at the end belongs to the next interval.

**Metrics** groups matching attempts by agent, then project. Job history uses
the same totals as Runs and project cards. A job with multiple backends stays
together under Multiple agents. The detail shows its individual stage attempts.
Loom /work counts invocations with qualified tickets, including their subagents.
It can cover the same work as job history, so select one source at a time.
Time is summed stage processing for jobs and invocation to commit for Loom.
Costs and times with incomplete coverage carry a separate count. A zero is
a measured value. The time filter uses the start of a job or invocation.

**Knowledge** uses the same `--loom-bin` option. With a Loom version that
supports `knowledge list`, `show`, `duplicates` and `review`, authenticated
Ticket clients can read and change the host’s knowledge store. Loom commits
and pushes confirmed decisions using the host’s Git configuration. Filing
also uses `tk` on the host’s `PATH`. That command needs to point to the same
Ticket service for the resulting ticket to open in Weaver.

Choose a project or Universal, search the workspace, compare a candidate with
a validated item and open its evidence. Skip applies only to that revision
in this browser. Validate, reject, restore, edit or copy to Universal after
review. For a ticket proposal, review the duplicate check and choose an
existing ticket or a new backlog ticket. If the ticket lands but archiving
fails, reload and check again. **Finish archive** keeps the original ticket
and the text it was filed with.

In Tickets, select a title or use the up and down arrows to move through the list.
Sort from a column heading or the toolbar. Show details on the right, below the list
or hide them. A ticket shows its criteria, history, parent, members, links and blocking
and satisfied dependencies. Follow a related title and use Back to return to your place.
Click an ID to copy the qualified ID or use the link button to copy a URL. The header
shows the running version and time of the last successful refresh. The refresh button
reads the current graph.

`tk server --listen 127.0.0.1:<port> --clients <file>` runs one long-lived graph of the central store for every client, rather than a snapshot per call. It resolves the store as `tk serve` does (`TK_STORE_ROOT` included), builds the graph at start and fails to start when the store cannot be read, and stops gracefully on SIGINT or SIGTERM. Each read stats the catalog, the tickets directory and every ticket file; the graph is rebuilt, under the shared store lock, only when one of them changed, so writes made by `tk serve`, the CLI, the watcher or by hand are seen on the next read. Writes go through the same entry points, exclusive store lock and preconditions as every other tk writer. It binds a loopback IP only. For as long as it runs, with clients connected or none, it syncs the central store with its git remote and runs the journal watch on the sync interval, as the holder of the machine's maintenance lock (see [Commit journal](#commit-journal)); `GET /api/status` reports both as `maintenance` (docs/api.md). Under `TK_STORE_ROOT` it runs neither and says so on stderr.

Callers are named in the clients file, a `0600` YAML list of `name`, `token_sha256` (the sha256 of the caller's bearer token in hex, `printf %s "$TOKEN" | shasum -a 256`) and, on exactly one, `owner: true`; a missing, loosely permissioned or ambiguous file fails the start. Every `/api` request, the event stream included, needs `Authorization: Bearer <token>`; the peer address and forwarded or Tailscale headers are never trusted, since behind Studio's Caddy every request comes from loopback. The caller's name is the source of its writes, and the server refuses to start with `TK_SOURCE` set. A client other than the owner marked `delegate: true` may pass a `source` on a write, recorded as `<name>/<source>`, so one client can write for many actors and stay named on each; the start is refused when `delegate` is not `true` or `false`, is `true` on the owner, or another client's name begins with `<delegate>/`. `GET /healthz` needs no token and carries no ticket data. Under `/api`: `GET /api/status` (snapshot, complete, namespaces, diagnostics, caller, owner), `GET /api/graph` (every ticket as a `ticket_list` row, or with `?full=true` as `ticket_show` returns it with every note plus `ticket_file`, its file as tk writes it, from which with `cross_project_parents` and `skips` `ticket.SnapshotFromGraph` rebuilds the server's snapshot; `?parent`, relative to `?project`, is resolved on the same reading and answered as `parent`), `GET /api/audit` (`tk audit --json`'s report), `GET /api/events` (Server-Sent Events, one `revision` event per revision, its id the snapshot token, honouring `Last-Event-ID`), `POST /api/<tool>` (any `tk serve` tool but `ticket_verify`, `ticket_verify_status` and `ticket_verify_cancel`, the JSON body its arguments, the body of a `200` its result; `repo` is refused, and so is `source` from any caller but a delegate) and `POST /api/verification_reports` (records a verify run made elsewhere, refused if the criteria changed; nothing runs on the server). Refusals are `{"error", "kind"}` with an HTTP status. `/mcp` serves the same tools over MCP's streamable HTTP transport to the same callers: each session takes its default project from the `project` query parameter of the URL that opens it (none means no default, never the server's directory), a bare ID in `id`, `dep_id` or `target_id` names a ticket in that project, a session answers only the caller that opened it, writes are the caller's, `source` and `repo` are held to `/api`'s rules, and `ticket_verify` and its status and cancel are not offered. [docs/api.md](docs/api.md) is the contract, with examples telling an unavailable service, an incomplete snapshot, an unknown ticket and an empty result apart. Start, stop, each rebuild and each request's caller are logged to stderr; tokens never are.

#### Global queries and Root

Every listing is answered off the whole store first and narrowed afterwards. A `project` scope, and the closed filter, narrow the rows only: which epic a child belongs to, whether a ticket is ready or blocked, and what status an epic derives are all decided over every namespace before the scope applies, so a project view and the central view never disagree. This is the contract weft and warp consume; the CLI flags above are the same rules.

- **Scope.** `all_projects` on `ticket_list`, `ticket_frontier`, `ticket_search`, `ticket_ready`, `ticket_blocked` and `ticket_inbox` lists every namespace and ignores the server's default project; it conflicts with `project`. `ticket_list` also takes `include_closed=true` to keep closed tickets in the rows (dropped by default unless `status` is set), so cancelled children of an epic are reachable.
- **Parent.** `parent` on `ticket_list` and `ticket_frontier` keeps only the children the graph places under that epic, in every namespace: a qualified `project/id`, or a bare ID relative to `project` (or the default project) — with neither, a bare parent is refused rather than searched for, since identical bare IDs exist in different projects. A parent that does not resolve, or is not an epic, is a refusal and never an empty listing. The response then carries `parent`: the epic's `id`, derived `status`, `type`, `complete`, `children_total` and `counts` (`done`, `closed`, `open`, `testing`, `ready`, `backlog`) over every child in every namespace, whatever `project` or the closed filter hid from the rows, so a consumer can tell a slice from the epic's whole.
- **Snapshot.** `ticket_list`, `ticket_frontier`, `ticket_search`, `ticket_ready`, `ticket_blocked` and `ticket_inbox` responses carry `snapshot`, the revision token of the one store reading the response was cut from, and `complete`, whether that reading saw the whole store; `ticket_list` also carries `namespaces`, the namespaces read in full. A paged `ticket_list` passes the first page's `snapshot` back on every later page: a page at an offset above 0 without it is refused, a store that changed in between is refused with `snapshot changed`, naming the new token, and the caller restarts from offset 0 — two revisions are never mixed into one membership or total.
- **Full rows.** `full=true` on `ticket_frontier` makes each row the ticket as `ticket_show` returns it with every note, off the same reading as the frontier.
- **Show.** `ticket_show` carries `namespace` (the ticket's project, empty on a single store). An epic also carries `children` (`id`, `title`, `status`, `type`, `namespace` — every child in every namespace, IDs qualified), `children_total`, `counts` and `complete`, all off one reading so the derived status and the counts agree; while `complete` is false, `diagnostics` names what could not be read and the epic reads neither done nor closed. A leaf whose parent does not make it a child carries `relationship_issue` saying why. A done or testing dependency in another project is not a blocker.
- **Create.** `ticket_create`'s destination is `project` — a registered project, or `_root` for an idea with no repository yet, refused until the catalog requires `root-namespace` — or `repo`, or the server's default project; with none of the three the create is refused (`no destination: pass project … or repo`) rather than landing somewhere inferred. `parent` may name an epic in another namespace, qualified, once the catalog requires `cross-project-parents`.
- **Verify.** `ticket_verify` runs commands only in the checkout registered on this machine for the ticket's own project — or, when the ticket carries `implementation: <project>`, for that project instead, never falling back to the ticket's own — or, with `dir`, in a further checkout this machine's `verify_checkouts` names for that project or a linked git worktree of either. A Root ticket (Root has no repository), a project with no checkout registered here, a registered checkout that is missing, and a `dir` belonging to none of those checkouts are each refused before anything runs, naming the reason, and nothing is recorded; the server's working directory, the store and a parent epic's project never stand in. `ticket_criteria` returns the parsed criteria and their `acceptance_id`; `ticket_verify` refuses a stale `acceptance_id` before running and does not record a run whose criteria changed underneath it. The report and the record carry the actual directory, the `implementation` project when set, the `acceptance_id` and the caller's `candidate`.

### Namespaces, Root and the catalog

A **namespace** is one directory under `<central_root>/tickets/` and the first half of every `project/id`. A **project** is a namespace with a repository registered behind it on some machine — the `path` in `~/.ticket/config.yaml` and `store: central` in the shared config. Registration is machine-local; the namespace is shared.

`--project <ns>` selects a namespace by name, and no repository is resolved or has to exist. `_root` is always selectable — writing to it is still the catalog's call — and any other name must be a registered project, a directory under `<central_root>/tickets`, or catalogued: an unknown one is refused rather than created. It is a selector like `--repo`, and passing both is refused.

**Root** is the built-in namespace `_root`, for ideas that need a stable home before they have a repository. It is always in the inventory and is bound to no repository — `tk init` refuses to register it, so nothing a registration drives (the journal watcher, auto-close) ever runs for it. Its tickets keep the ordinary `_root/slug-hash` shape, so nothing about IDs changes when an idea later becomes a project: register the real repository and file the implementation tickets there.

`<central_root>/catalog.yaml` is the shared **namespace catalog**. It sits beside `config.yaml`, outside every namespace directory, and syncs with the store:

```yaml
required_features:
  - root-namespace
namespaces:
  _root: {kind: root}
  warp:  {kind: project}
  code:  {kind: legacy}
```

`kind` is `root` for Root, `project` for a registered project, and `legacy` for a directory that predates the catalog and has no repository registration — admitting one invents no registration and moves nothing. `required_features` is both the compatibility contract and the activation marker: every binary sharing the store must implement each feature listed, and `root-namespace` being listed is what allows writes to `_root`. A `.namespace` marker inside each namespace directory keeps an empty namespace in git, so one that has never held a ticket survives a clone and reads as *empty* rather than *missing*.

`ticket.ReadInventory` is the read-only view consumers take of this: every namespace with its kind, registration, repo path, directory, marker and state, plus `Complete` and `Diagnostics`. No catalog, a catalogued namespace with no directory or marker, a config entry binding `_root` to a repository, or a required feature this binary lacks each make the inventory incomplete and are named — never reported as an empty, healthy store. A malformed catalog or config is an error, not an empty result.

**Cross-project parents.** `cross-project-parents` in `required_features` is what lets a leaf name an epic in another namespace as its parent. The relationship graph is read the same way before and after: the snapshot every reader and writer shares (`FileStore.Snapshot`, `MultiStore.Snapshot`) resolves references relative to their owner, derives every epic from its children in every namespace, and reports what it could not read. Every write takes one cross-process store lock — a file under the user's cache directory, never in the synced tree — validates against the snapshot taken under it, and only then takes the per-ticket lock; a callback handed to `ticket.Mutate` must not reach back through the store (an `Update`, a `Mutate`, a listing, or a `Get` of an epic), which is refused with `ErrStoreLockTimeout` rather than allowed to deadlock.

**Compatibility.** Every central write — CLI, MCP, embedded library — passes one guard before it touches the store: a catalog requiring a feature outside `ticket.SupportedFeatures` refuses the write and says the binary must be replaced, and a write to `_root` is refused until `root-namespace` is required. Reads are never gated, and a store with no catalog behaves exactly as it did before the catalog existed. The guard only protects binaries that carry it: **tk binaries released before this guard ignore the catalog and the markers entirely**, so activating Root requires coordinated replacement of every tk binary, embedded library and long-lived process (MCP servers, watchers) sharing the store — a marker alone cannot make an already-released binary refuse.

**Activation.** `tk activate` turns the features on: by default both `root-namespace` and `cross-project-parents`, or only those named with `--feature` (repeatable). It catalogues every namespace the inventory finds that the catalog does not yet list — Root as `root`, a registered project as `project`, any other directory as `legacy`; an existing entry keeps its kind — writes each namespace's `.namespace` marker, and adds the features to `required_features`. `catalog.yaml` is edited in place, keeping its entries, styles and comments, and replaced atomically; no ticket file is read to be rewritten, nothing is moved and no registration is invented. Everything is checked under the store lock before anything is written, and any failed check refuses the whole activation, naming every cause: a catalog that cannot be read or requires a feature this tk lacks, a requested feature this tk does not implement, no tickets directory, a `_root` config entry or a `_root` directory not catalogued as Root (`ticket.PreflightActivation`), a catalogued namespace with no directory, a namespace path that is not a real directory or a marker that is not a regular file, a catalog holding features or namespaces through a YAML merge key (`<<`) that the fields being added would override, and — when `cross-project-parents` is being turned on — any ticket already naming a parent in another namespace, or an unreadable file that could, since the feature would make it that epic's child without review. `--dry-run` reports the plan and the refusals and writes nothing; `--json` returns the plan with the inventory it was read from. Re-running an activated store writes nothing. Library: `ticket.Activate`, `ticket.ErrActivationRefused`. The release and rollback procedure around it is [docs/rollout-root-cross-project.md](docs/rollout-root-cross-project.md).

### Isolated stores (`TK_STORE_ROOT`)

Set `TK_STORE_ROOT` to an absolute path and tk resolves its whole store against that root instead of the configured `central_root` — for a test harness driving `tk serve`, or anything else that must not write to the real store:

```bash
TK_STORE_ROOT=/tmp/tk-sandbox tk serve
```

With the override set:

- The store is `<root>/tickets/<project>/`, the shared config `<root>/config.yaml`, and the local config `<root>/.ticket/config.yaml`. Neither the configured store tree nor `~/.ticket/config.yaml` is read or written.
- `tk serve` starts without a `~/.ticket/config.yaml` at all — the override is the configuration.
- No sync and no journal watch run, so nothing is committed or pushed and no ticket is auto-closed. `tk serve` and `tk server` start neither loop (and log that they did not), and `tk sync`, `tk watch` and `tk recompute` refuse to run at all: sync would commit and push whatever git repo encloses the sandbox, and the commit journal stays under `$HOME`, which the override does not move — so watch would auto-close sandbox tickets while journalling into the real home, and recompute would delete and rebuild your journal for any project name the sandbox happens to register. The commit journal is the one *store* path `$HOME` still decides; every other store path the override resolves for itself, the mutation log included — it is appended by every write and so cannot be refused the way those commands are, and under the override it lands at `<root>/state/<project>/mutations.jsonl` rather than in the machine's real audit trail.
- `tk init` still registers a project — a harness needs it to, since central writes to an unregistered project are refused — but it skips the store's git bootstrap. A throwaway store keeps no history, and bootstrapping one nested inside another repo would stage and commit that repo's worktree.
- `verify_allow` is the setting the override does not move: it is read from `~/.ticket/config.yaml` always. The override root belongs to whoever set the variable, and the list decides code that runs as you — so following it there would let a sandbox widen the allow-list (`verify_allow: [sh]`), and a sandbox with no config would restore the defaults over an allow-list you had narrowed. Pinning it to `$HOME` bounds what a *store root* can supply, not a caller who also controls the environment: whoever can set `TK_STORE_ROOT` can generally set `HOME` too.
- A value that is not an absolute path is an error, on any command, before any store is resolved. There is no fall-back to the configured store — a silent fall-back is the failure this exists to prevent. The empty string is such a value: `TK_STORE_ROOT=` is a store root tk cannot resolve, not an unset variable.

The guarantee covers tk's own store resolution and nothing wider. Two things are outside it, by design and under separate controls:

- **`ticket_create`'s `repo` argument.** It resolves a caller-supplied absolute path before any config lookup, so its write target sits outside the override by construction.
- **Commands a ticket's `verify` lines run.** `verify_allow` defaults include `go` and `make`, and `go run pkg@version` or `make -f <file>` run code from outside the repo — code that can reach any path. The allow-list is pinned to `~/.ticket/config.yaml`, but the *directory* a verify command runs in is not: it comes from the project `path` in whichever config wins, so under the override the sandbox root names it — `make` there runs that directory's Makefile. See [What may run](#what-may-run).

### Hosted mode (`server`)

A machine whose `~/.ticket/config.yaml` names a `server` reads and writes production tickets through that [`tk server`](#the-graph-service-tk-server) instead of a central store of its own. It is opt-in per machine, so it is switched on machine by machine at cutover, by the procedure in [docs/rollout-hosted-tk.md](docs/rollout-hosted-tk.md):

```yaml
server: https://tk.enderrealm.com
server_token_file: /Users/you/.ticket/server-token   # the default
projects:
    myproject:
        path: /Users/you/code/myproject
        store: central
        verify_timeout: 5m
```

The token file holds the bearer token the server's clients file knows by its sha256; tk refuses a token file with any group or other permission bit (`chmod 600`). The token goes in the `Authorization` header and nowhere else — never an argument, a URL or an error. `server` is an `https` URL, or `http` to a loopback address only, since the token rides on every request.

What stays on the machine is what only it knows: the project paths (`tk status --json`'s `projects[].path`, which harnesses start runs in), its worktrees, and its verify policy. `tk init` in a checkout maps it to a project the server registers, in the local config alone, and creates nothing on the server.

These commands run against the server, with the output, JSON shapes, IDs and exit codes they have locally: `status`, `query`, `show`, `ls`, `frontier`, `criteria`, `verify`, `land`, `pass`, `fail`, `retest`, `create`, `edit`, `add-note`, `dep` (adding an edge), `attach`, `claim` and `release`. A claim made this way names the server's machine, not this one. `tk status` reports the server's sync of the store as `sync_status`: `ok`, `blocked: <reason>`, or `unknown: ...` when the server reports no sync state. Project selection is unchanged — `--project`, `--repo`, or the working directory through the local path mapping, git remote or directory name — and a qualified `project/id`, Root's included, reads the ticket in its own namespace. Every other command (store administration such as `sync`, `move`, `activate`, `recompute`, `audit` and `watch`) is refused, naming hosted mode. A `central_root` the machine still has is never read or written: it is a clone the server has replaced.

`tk verify` reads the ticket and its criteria from the server and runs the commands here, exactly as a local run does — this machine's checkout or `--dir` worktree, its `verify_allow` and `verify_timeout`, `--check` and `--criterion` — then posts the report to `/api/verification_reports` — a `--criterion` run with its index, so the one criterion is recorded alone as it is locally. The server records it only against the criteria its `acceptance_id` names: a contract changed during the run, a store that cannot save the record, or a server that cannot be reached is `record_error` in the report (a warning on stderr without `--json`), the results stand beside it, and the exit status is the run's. `--candidate` names what was under test in the report and the record.

`tk serve` is a stdio adapter onto the server's `/mcp`, so an agent configured with it keeps the same tools. It opens a session for the project its working directory resolves to when the server holds it, and for none otherwise, and forwards every tool with its name, schema and result unchanged. `ticket_verify`, `ticket_verify_status` and `ticket_verify_cancel` run on this machine as `tk verify` does — its checkout, or with `dir` a further one from its `verify_checkouts` or a linked worktree of either, its `verify_allow` and `verify_timeout` — and record through `/api/verification_reports`; jobs stop on `ticket_verify_cancel` or when the agent disconnects, and `ticket_store_info`'s `verify_policy` is this machine's. Writes are attributed to this machine's caller, so a `source` argument is refused, as is `repo`. It holds no store and runs no sync or journal watch.

`tk edit` clears nothing in hosted mode: the server's `ticket_edit` reads an empty value as no change, so an empty `--title`, `--description` or similar, and a `--tags` that leaves no tag once empty parts are dropped, are refused rather than ignored. `tk dep --cargo ""` is refused for the same reason.

When the server cannot be reached, or answers that it is unavailable, every routed command fails, naming the server, and nothing is queued: an edit made while it is down is not made. A hosted `tk query`, `tk ls` and `tk frontier` each make one read of the server (`GET /api/graph`, with `full=true` where the rows are printed in full or `--parent` decides membership, or `ticket_frontier`, with `full` under `--json`), so every row comes off one snapshot as it does locally, and a ticket another client deletes meanwhile is listed as that snapshot held it rather than failing the listing. A hosted `tk ls --parent` has the server resolve the parent on that read, as a local run resolves it: a bare ID or fragment in the selected project, or qualified. `tk show` rebuilds the document from the ticket's sections, so prose outside them and all but the last test and mark row are not shown.

Under `TK_STORE_ROOT` a machine is never in hosted mode: an isolated store stays local and nothing contacts the server.

## Development

### Testing the MCP server locally

`.mcp.json` includes a dev server entry (disabled by default) pointing to the locally built `./tk` binary:

- **`tk-dev`** — multi-project mode (`./tk serve`)

To test MCP changes:

1. Build the binary:
   ```bash
   go build -o tk .
   ```

2. In Claude Code, open `/mcp` and:
   - Disable the global `plugin:forge:tk` server
   - Enable `tk-dev`

3. When done, swap back: disable the dev server, re-enable `plugin:forge:tk`.

## Releasing

The git tag is the single source of truth for the version. There is no version constant in source: `cmd/root.go` declares `Version = "dev"`, and GoReleaser injects the tag's value via ldflags at build time. **Tagging is what releases** — pushing a `v*` tag triggers the build.

Pick the new version from the `[Unreleased]` changelog entries against the latest tag: new `Added`/`Changed` items → minor bump (`7.5.1` → `7.6.0`); `Fixed`-only → patch bump (`7.5.0` → `7.5.1`).

1. Run the tests — must be green:

   ```bash
   go test ./...
   ```

2. Update `CHANGELOG.md` — rename the `[Unreleased]` heading to a versioned heading with today's date:

   ```markdown
   ## [7.6.0] - 2026-06-08
   ```

3. Commit, then tag and push (commit and tag are pushed separately):

   ```bash
   git commit -am "release: v7.6.0"
   git tag v7.6.0
   git push
   git push origin v7.6.0
   ```

4. The `v*` tag push triggers the release workflow in GitHub Actions; plain `master` pushes run CI only:
   - **Tests** run first (`go vet ./...`, then `go test ./...`); a failure in either publishes nothing
   - **GoReleaser** (`release --clean`), pinned to an exact version, builds darwin/linux binaries (amd64 + arm64) and publishes a GitHub release with archives + checksums
   - **Homebrew** tap updated in `EnderRealm/homebrew-tools`

Required repository secrets: `GITHUB_TOKEN`, `TAP_GITHUB_TOKEN`.

### Monitoring & Debugging Releases

```bash
# Watch the release workflow
gh run list --limit 1
gh run watch <run-id> --exit-status

# If it fails, check logs
gh run view --log-failed

# If assets were partially uploaded (rerun fails with "already_exists"),
# delete the draft release and retry
gh release delete v2.1.0 --yes
gh run rerun --failed
```

`TAP_GITHUB_TOKEN` is a fine-grained PAT with Contents (read & write) permission on `EnderRealm/homebrew-tools`. If it expires, the Homebrew step will fail with a 401. Regenerate and update:

```bash
gh secret set TAP_GITHUB_TOKEN
```

## License

MIT
