# `tk server` HTTP API

`tk server --listen 127.0.0.1:<port> --clients <file>` serves one live graph of the central
store. Everything under `/api` is the same ticket operations `tk serve` offers over MCP,
answered off that graph, to the callers the clients file names; `/mcp` serves them over MCP
itself (see [`/mcp`](#mcp)). Studio's Caddy forwards `https://tk.enderrealm.com` to the
loopback port.

## Authentication

Every `/api` and `/mcp` request, the event stream included, carries
`Authorization: Bearer <token>`.
Nothing else on a request identifies a caller: behind Caddy every request arrives from
`127.0.0.1`, any local uid can reach the loopback port, and `X-Forwarded-For`, `Host` and
`Tailscale-*` headers are ignored. A request without a token naming a configured client is
answered `401` with `WWW-Authenticate: Bearer realm="tk"` and the error body below, before
anything is read or written.

The authenticated caller's name is the `source` of every write it makes: the mutation log,
an action receipt, a test's or mark's `by`, a verdict row. A `source` argument is refused with
`400`, unless the caller is a [delegate](#delegates). `tk server` refuses to start with
`TK_SOURCE` set, since the store would attribute every write to it instead.

`GET /healthz` needs no token and carries no ticket data: the body is `ok`, and the `Tk-Version`
header is the version that is running.

### The clients file

YAML, mode `0600` (no group or other permission bits), exactly one client marked `owner`:

```yaml
clients:
  - name: steve
    owner: true
    token_sha256: 9f86d081884c7d659a2feaa0c55ad015a3bf4f1b2b0b822cd15d6c15b0f00a08
  - name: weft
    token_sha256: 60303ae22b998861bce3b28f33eec1be758a213c86c93c076dbe9f558c11c752
  - name: shuttle
    delegate: true
    token_sha256: 48f42260a8448caa7a9ca1af2630a086da42c48fb009755da7e8bac819490836
```

Hash a token for it with `printf %s "$TOKEN" | shasum -a 256`. Keep a token out of every
process's arguments, where other local users can read it: `printf` is a shell builtin, and
curl reads the header from stdin with `-H @-`, as in the example below. The start is refused when the
file is missing, has any group or other permission bit, has no owner or more than one, has an
entry with no name, repeats a name, holds a hash that is not 64 hex characters or that two
clients share, or has a `delegate` the rules below refuse. The file is read at start; restart the server after editing it. The log names
the caller of each request and never a token.

### Delegates

A client that writes on behalf of many actors is marked `delegate: true` (`false` when absent).
It may name the actor as `source` on any write, over `/api`, `/mcp` and
`/api/verification_reports` alike, and the write is recorded as `<caller>/<source>` everywhere
the caller's name would be, with the whitespace around `source` trimmed:

```
POST /api/ticket_add_note   (as shuttle)

{"id": "loom/l-0004", "text": "seen again", "source": "observer:loom/flaky-tests"}
```

is attributed to `shuttle/observer:loom/flaky-tests`. Without a `source` the write is
`shuttle`'s. The authenticated caller is always the prefix, so a `source` of `steve` is recorded
as `shuttle/steve`, never as the owner's write.

- A `source` from a caller that is not a delegate, the owner included, is `400 bad_request`.
- A delegate's `source` that is blank or not a string is `400 bad_request`. On `/mcp` each of
  these is a tool error with the same message.
- The start is refused when `delegate` is anything but `true` or `false` (an empty value, `yes`
  and a quoted `"true"` included), when the owner is marked `delegate: true`, and when another
  client's name begins with `<delegate>/`, since a sub-source could spell it.

## Errors

Every refusal is JSON with an HTTP status:

```json
{"error": "<the operation's own message>", "kind": "<class>"}
```

| Status | `kind` | Meaning |
|---|---|---|
| 400 | `bad_request` | The body is not a JSON object, an argument is unknown or mistyped, `repo` was passed, or `source` was passed by a caller that is not a delegate, or blank or not a string by one that is |
| 401 | `unauthenticated` | No bearer token naming a configured client |
| 404 | `not_found` | A ticket the call names does not exist |
| 404 | `unknown_operation` | No such operation |
| 404 | `not_served` | An operation that runs commands on the server host (`ticket_verify`, `ticket_verify_status`, `ticket_verify_cancel`) |
| 409 | `snapshot_changed` | A later page asked for against a revision the store has moved past; the message names the new token |
| 409 | `precondition_conflict` | `ticket_apply_action` or `ticket_edit` held against a state the ticket has left; re-read and decide again |
| 409 | `action_conflict` | The action ID was already used with different content |
| 409 | `claim_conflict` | Another owner holds a live claim |
| 409 | `conflict` | The ticket's file changed under the write; re-read and apply again |
| 409 | `criteria_changed` | A verification report against criteria the ticket no longer has |
| 422 | `transition_not_permitted` | The transition does not apply to the ticket |
| 422 | `unreadable` | The ticket's file exists and cannot be read as a ticket, on any operation naming it |
| 422 | `refused` | Any other refusal by the operation, with its message |
| 503 | `unavailable` | The store cannot be read (every endpoint, tool calls included, answers this before running anything), the server is stopping, or `/api/audit` cannot read the ticket config |

## Telling outcomes apart

**The service is unavailable.** The connection is refused (the server is not running), or
Caddy answers `502`, or the server answers `503`:

```
$ printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -s -H @- -o /dev/null -w '%{http_code}\n' https://tk.enderrealm.com/api/status
502
```
```json
{"error": "read the ticket graph: open /…/tickets: permission denied", "kind": "unavailable"}
```

**The snapshot is incomplete.** `200`, with `complete: false` and the files that were not
read in `skipped_files` (listings) or `diagnostics` (`/api/status`, `/api/graph`). The rows
are real but may be missing the tickets those files hold, and no epic reads done or closed:

```json
{
  "tickets": [{"id": "warp/e-0005", "title": "Release", "status": "open", "type": "epic", "priority": 2, "deps": [], "links": [], "created": "2026-01-01T00:00:00Z", "workflow_kind": "coding"}],
  "total": 3, "offset": 0, "limit": 1,
  "snapshot": "22555c467591304847d4459d42f2e45cb284d2935518b3115fd1052e1f9b6c4b",
  "complete": false,
  "namespaces": ["_root", "loom", "warp"],
  "skipped_files": [
    {"project": "loom", "file": "broken-9999.md", "kind": "unreadable",
     "error": "parsing frontmatter: yaml: line 2: mapping values are not allowed in this context",
     "epic_status_degraded": true}
  ]
}
```

**The ticket is unknown.** `404`, `not_found`:

```
POST /api/ticket_show  {"id": "loom/nope-0000"}
```
```json
{"error": "ticket not found: project loom: ticket nope-0000 not found", "kind": "not_found"}
```

**The result is empty.** `200`, an empty array and `complete: true`, with no `skipped_files`:

```
POST /api/ticket_list  {"project": "vacant"}
```
```json
{"tickets": [], "total": 0, "offset": 0, "limit": 50,
 "snapshot": "0d6c…", "complete": true, "namespaces": ["_root", "loom", "vacant", "warp"]}
```

An empty result with `complete: false` is not known to be empty.

## Endpoints

### Weaver and `GET /api/dashboard`

The static Weaver shell at `/` and its assets under `/web/` contain no ticket data.
The browser uses the same bearer-authenticated endpoints as other clients.
`GET /api/dashboard` returns the running tk `version`, `snapshot`, `complete`,
`namespaces`, optional `diagnostics` and `tickets` from one reading. When the server
runs a release, `release` has its `tag`, such as `v8.19.0`, and `live_at`, when that
release first started on this host (RFC 3339 UTC). A restart on the same release keeps
`live_at`. The server records it in `~/.ticket/state/server-release.json`, and omits it
when that file cannot be read or written and under `TK_STORE_ROOT`. A build that is not
a release has no `release`. Each row wraps
the normal `ticket_list` summary in `ticket`. A duplicate qualified ID appears in
the diagnostics and is omitted from the rows because it cannot be opened unambiguously.

The row also carries the following fields when applicable. False flags and zero counts
are omitted.

| Field | Meaning |
| --- | --- |
| `frontier` | The ticket is on the snapshot's frontier across all namespaces. |
| `blocked` | Open or ready work with an unresolved dependency or a `waiting_on` value. |
| `parent` | Qualified parent of a valid member. |
| `has_criteria`, `test_count` | Whether any criteria parsed and the number marked for a person on a nonterminal ticket. |
| `checks` | For tickets in testing only, the ordered manual criteria and instructions (`criterion`, `instruction`). Their 1-based positions are the `checks` indexes for a failure. Absent when there are none. |
| `revision` | Opaque ticket version. Compare with `ticket_show`’s `precondition` before showing the detail alongside its summary. |

Use `POST /api/ticket_show` with the qualified ID for text, notes and the current
write precondition. A partial view can still contain usable records.

`ticket_create` and `ticket_edit` accept an optional `deps` array of exact ticket
IDs. A bare dependency belongs to the ticket's namespace. The array replaces the
set in the same write, preserving annotations on retained edges. An omitted array
leaves edges alone and an empty array removes all of them. Use `clear_fields` on
`ticket_edit` to erase any of `description`, `design`, `acceptance` and `tags`
before applying supplied values. To clear a parent, pass `parent: ""`. Supply the
`precondition` from the read that informed the edit. A conflict requires another
read and a fresh decision.

### Weaver Shuttle reads

When `--shuttle-url` is supplied, the dashboard includes `shuttle_origin`.
Authenticated `GET /api/shuttle/service`, `runs`, `queue` and `questions` under
that prefix return the corresponding `weft-service/v2` envelopes. Only
`runs` accepts a query, `before=<run_id>` for the next page. Each request uses
the normal Ticket authorization and separate `X-Weaver-Shuttle-Origin` and
`X-Weaver-Shuttle-Token` headers. Follow-up reads name the discovered host
in `X-Weaver-Shuttle-Host`. The server sends only the latter service's
bearer credential to the configured origin and does not follow redirects.

Disabled adapters return `not_served`. A changed origin or host returns
`shuttle_changed`. A rejected provider credential returns `shuttle_token`,
leaving the Ticket connection usable. Other v2 errors carry their code
prefixed by `shuttle_`. The service never treats a failed read as an empty list.

Weaver also reads `runs/<id>` and
`runs/<id>/output?segment=&stage=&occurrence=&attempt=` under
`/api/shuttle/`. For commands it posts a v2 JSON body to
`runs/<id>/{answer,stop,resume,fresh}`. The adapter checks the expected
host against discovery before forwarding a command. It preserves the
`Idempotency-Key`, response status and replay indication. An accepted
queue entry describes the queued work, without predicting its outcome.

For report decisions it reads `tickets?project=<project>`, one project at a
time, `tickets/<project>/<ticket>` and `tickets/<project>/<ticket>/rework-rounds`.
It posts to `tickets/<project>/<ticket>/report` and
`tickets/<project>/<ticket>/correct`, with the reviewed revision as `read_updated`
in the body. No other ticket route or query is forwarded. Edits and test results
use the Ticket operations above.

Hosts advertising the `books` capability supply `GET /api/shuttle/books`
and `GET /api/shuttle/books/<namespace>/<epic>`. Weaver reads documents
only for the selected epic namespaces, including `_root`, and compares each
returned book revision with the catalog before showing the phases.

For the `notebook` capability the adapter reads `GET /api/shuttle/observers`,
`observers/<domain>/<name>/entries` and a named entry below that path.
Weaver scopes entries before requesting detail. A detail whose revision or
ticket differs from the notebook listing is marked stale.

### Weaver Loom reports

With `--loom-bin /absolute/path/to/loom`, the dashboard includes
`loom_available: true`. Each authenticated POST below runs a fixed command on
the Ticket host with Loom's own configuration. It returns Loom's JSON document
without the process's stderr. Summaries can include local paths, command
arguments, session titles and commit subjects. All configured Ticket callers
have the same read access. Project selection scopes the view in the browser.

| Path | JSON request |
| --- | --- |
| `/api/loom/sessions` | `{"projects":["ticket","loom"]}` with at least one project |
| `/api/loom/session-report` | `{"agent":"codex-cli","session":"<session_id>"}` |
| `/api/loom/run-report` | `{"run":"<worker_run_id>"}` from a Shuttle segment |
| `/api/loom/cost-report` | `{"projects":["ticket","loom"]}` with optional `since` and `until` |

The cost report includes only invocations with a qualified ticket in the
requested projects. A row covers the worker and any reported subagent cost.
Several run IDs can belong to one invocation. Reports from those IDs supply
evidence and never add a second charge to that row.

The first two accept optional `since`, `until` and `cursor`. Each page holds
up to 1,000 records. Repeat the same selection with `next_cursor` until null.
Loom's `not_found` and `unavailable` documents retain their states. A missing
adapter returns 503, a malformed selection 400, a failed command or invalid
report 502. A report is limited to 16 MiB and a request to 25 seconds.
Nothing in this interface changes Loom's configuration.

### Weaver Loom knowledge

`--loom-bin` also enables the following authenticated POST requests. They
run as the server user with the host's Loom store and Git configuration.
Every configured Ticket caller can review knowledge. Loom reads and files
tickets using the host's `tk` and its own configured credentials.

| Path | JSON request |
| --- | --- |
| `/api/loom/knowledge/list` | `{"projects":["ticket","loom"]}`. Universal is included even for an empty selection. |
| `/api/loom/knowledge/show` | `{"ref":"<path from list>"}` |
| `/api/loom/knowledge/duplicates` | `{"ref":"<ticket proposal ref>"}` |
| `/api/loom/knowledge/review` | `{"action":"reject","ref":"<ref>","revision":"<revision from show>"}` |

The ref is an opaque identity. A frontmatter ID may occur more than once.
Read `complete` on the list and treat all text, including `show`'s full
`item.body`, as plain text. A review is a single Loom request on stdin,
up to 2 MiB. `validate`, `reject`, `restore` and `copy_to_universal` take only
the three fields above. After copying, edit the returned item. `edit` also
takes `body` with the entire file. `file` takes `check` from `duplicates`
and either `ticket` (a qualified ID for a note) or `create: true`.

Read the JSON `state` even on HTTP 200. `refused` and `failed` require fresh
review. For `duplicates_changed` show the new `duplicates` and ask again.
On a `partial` filing, `ticket.id` identifies the existing write. Re-read
the proposal and its duplicates, then finish the archive with `filed_as`.
An `ok` decision stands even if `record.committed` or `record.pushed` is
false. The read limits above apply, with up to two minutes for review.
A 502 `loom_unconfirmed` leaves the outcome unknown. Check the item and
any ticket filing before retrying.

### `GET /api/status`

The current revision, who is asking, and the machine's sync and journal loops.

```json
{
  "snapshot": "22555c467591304847d4459d42f2e45cb284d2935518b3115fd1052e1f9b6c4b",
  "complete": false,
  "namespaces": ["_root", "loom", "warp"],
  "diagnostics": ["\"loom/broken-9999.md\" (unreadable): parsing frontmatter: yaml: line 2: mapping values are not allowed in this context"],
  "caller": "steve",
  "owner": true,
  "maintenance": {
    "owner": true,
    "holder_pid": 4120,
    "cycles": 812,
    "sync": {
      "last_attempt": "2026-12-22T18:04:05Z",
      "last_error": "git push failed after rebase (! [remote rejected] master -> master (pre-receive hook declined))",
      "last_success": "2026-12-22T18:03:55Z"
    },
    "journal": {
      "last_cycle": "2026-12-22T18:04:06Z",
      "projects": {"warp": {"appended": 1, "closed": 1}}
    }
  }
}
```

`maintenance` is absent under `TK_STORE_ROOT`, where the server runs neither loop. Otherwise
the server ticks on the sync interval for as long as it runs, whether or not any client is
connected, and runs a Git sync cycle of the central store and a journal cycle only while it
holds the machine's maintenance lock (`~/.ticket/state/maintenance.lock`), which one `tk
server`, non-hosted `tk serve` or `tk watch run` holds at a time; the others take it over
when the holder exits.

- `owner` says whether this server holds it, and `holder_pid` names the process that does.
  `cycles` counts the cycles this server ran; it stays `0` while another process holds the lock.
  `sync` is the holder's: it records it in `~/.ticket/state/maintenance-sync.json` after each
  cycle, a server that does not hold the lock reports it from there, and a new holder, after a
  restart or a takeover, carries it on.
- `sync`: `last_attempt` is the last cycle, `last_error` its warning (absent when it was
  clean), and `last_success` the last clean cycle, kept across failures. A cycle pushes
  whenever the branch carries ticket commits its upstream lacks, so commits a failed push left
  behind go out on the next cycle without a new edit, unless the branch also carries commits
  outside the store (an enclosing repo owner's), when it pushes nothing and reports the sync
  as pending; with a remote but no upstream, each cycle
  reports those commits as an error until one is set. Absent times mean no cycle has run, or the store is
  not in a git repository.
- `journal`: `last_cycle` and, per project with `auto_link` or `auto_close`, the commits
  `appended`, the tickets `closed` (landed), `warnings` and `error`; `error` beside
  `last_cycle` means the config could not be read. In a checkout with a remote a cycle fetches
  and walks the checked-out branch's upstream, so a commit lands once it is pushed, from any
  machine, and never while it is only local.

### `GET /api/graph`

The whole graph off one reading: `snapshot`, `complete`, `namespaces`, `diagnostics`,
`cross_project_parents`, `skips` and `tickets`, every ticket as a `ticket_list` row.
`cross_project_parents` is whether the store's catalog requires `cross-project-parents`, so a
leaf may be the child of an epic in another namespace. `skips` is what the reading could not
read, structured, in the order `diagnostics` renders it (`[]` when nothing): each a `project`
(the namespace; absent for the catalog), `file`, `kind` and `error`. A namespace that could not
be read, or is catalogued with no directory, is one skip of kind `namespace` whose `file` is
empty; a catalog that could not be read is one of kind `namespace` with no `project`.

`GET /api/graph?full=true` is the same reading with every ticket in full: each row is what
`ticket_show` returns for it with `notes_limit: 0` — the body sections, every note, the
`precondition`, `audit` and, for an epic, `children`, `children_total` and `counts` — plus
`ticket_file`, the ticket as tk writes its file, so a consumer rebuilds the graph from one
request rather than one `ticket_show` per ticket, and every row, `snapshot` and `complete` come
off the same snapshot. Rows are in the same order as without it. `full` is `true` or `false`
(`1` and `0` too); a value that is not a boolean is `400 bad_request`.

**Rebuilding the snapshot.** A Go client holding no store passes the `full=true` body to
`ticket.SnapshotFromGraph` (`github.com/EnderRealm/ticket/v8/pkg/ticket`) and gets back the
`*ticket.Snapshot` the server answered from: each ticket parsed from its `ticket_file`, holding
its row's `precondition`, and the graph built from them by the rules the server's own snapshot
was, under `cross_project_parents` and `skips`. Its `Get`, `Tickets`, `Children`, `IsBlocked`,
`Namespaces`, `Diagnostics`, `Complete` and `ticket.RelationshipIssue` answer as the server's,
and `Revision()` is the served `snapshot`. `Snapshot.Frontier()` is `ticket.FrontierOf` over
it with every dependency resolved through the snapshot, for a client with no store to pass.
A body whose rebuilt `snapshot` or `complete` is not the one served is refused rather than
returned, so a `complete: false` response never rebuilds into a complete snapshot; so is one
with no `cross_project_parents` (a server that predates it) or a row with no `ticket_file` (a
response without `full=true`).

A rebuilt ticket holds everything its file holds — body, notes, attachments, every test and
mark, extra fields, the claim — and these differ from the server's copy:

- An epic's `ticket_file` carries the status and completed date it derives, not the ones its
  file stores, so an audit over a rebuilt snapshot finds no `epic_status` drift; the row's
  `audit` is the server's.
- A legacy `## Review Log` the server's read stripped from a body is not counted, so the
  `legacy-review-log` finding is likewise only in the row's `audit`.
- Dates are whole seconds in UTC, as tk writes them; a hand-written fraction or offset is not
  kept.

`GET /api/graph?parent=<id>&project=<ns>` resolves `parent` on the same reading, by the rules
`tk ls --parent` uses locally: a qualified ID exactly, or a bare one in `project` exactly and
then as a fragment. The response carries `parent`, the qualified ID it resolved to, beside the
rows, so a client decides membership off the epic's full row (with `full=true`) and the rows
the same snapshot gave. A parent that resolves to nothing is `404 not_found`; an ambiguous
fragment, an ID two files claim, and an ID in a namespace that could not be read are
`422 refused`, each with the text a local run prints. `parent` need not be an epic: the
caller checks the row's `type`.

### `GET /api/audit`

`tk audit --json`'s report over the whole store: `violations`, `epic_status`, `content`,
`skipped`, `skipped_files`, `project_names`. A single ticket's findings are `ticket_show`'s
`audit`.

### `POST /api/<tool>`

Every `tk serve` MCP tool but the three `not_served` ones, by name, with the tool's arguments
as the JSON body (`{}` or an empty body for none). A `200` body is the tool's result exactly as
MCP returns it; the tool descriptions (`tk serve`, `tools/list`) and the README document each
one. Reads: `ticket_list`, `ticket_show`, `ticket_search`, `ticket_ready`, `ticket_frontier`,
`ticket_blocked`, `ticket_inbox`, `ticket_criteria`, `ticket_verdict_current`, and
`ticket_store_info` (the store's projects and which are unregistered). Writes: `ticket_create`,
`ticket_edit`, `ticket_delete`, `ticket_add_note`, `ticket_dep`, `ticket_link`,
`ticket_attach`, `ticket_claim`, `ticket_release`, `ticket_apply_action`, `ticket_discover`,
`ticket_verdict_record`.

`repo` on `ticket_create` and `ticket_discover` is refused: it names a checkout on the server
host. Name the destination with `project`.

```
POST /api/ticket_claim
Authorization: Bearer <token>

{"id": "loom/l-0004", "owner": "weft-run-17", "ttl": "90m"}
```
```json
{"error": "claim conflict: loom/l-0004 is claimed by steve-session on studio until 2026-12-22T19:00:00Z", "kind": "claim_conflict"}
```

**Paging.** `ticket_list` takes `limit` and `offset`; pass the first page's `snapshot` on every
later page. A store that changed in between is `409 snapshot_changed`, naming the new token;
restart from offset 0 with it.

```json
{"error": "snapshot changed: the store was modified since 22555c46… was issued; restart from offset 0 with snapshot 9b0e17…", "kind": "snapshot_changed"}
```

**Conflicting writes.** Hold a write against what was read by passing the `precondition`
`ticket_show` returned: `ticket_apply_action` takes it with a stable `action_id`, and
`ticket_edit` takes it for a field edit. A stale precondition is `409 precondition_conflict`
and writes nothing; re-read and decide again. An edit without one makes no claim about the
state it was decided on and applies to whatever the ticket holds, so a second client's edit
of the same field from an older read overwrites the first. Resending the same `action_id`
with the same content after a lost response answers `replayed: true` and applies nothing
twice.

### `POST /api/verification_reports`

Records a verify run made where the code is — `tk verify --json` on the caller's machine — as
the ticket's Test Results, the record `tk verify` writes. A `tk verify` in hosted mode (README,
Hosted mode) posts its report here itself. Nothing runs on the server. The body
is the verify report, so the CLI's output posts as it stands, with the ticket's project in the
`project` query parameter:

```
tk verify <id> --json | curl -s -H @<(printf 'Authorization: Bearer %s\n' "$TOKEN") \
  -H 'Content-Type: application/json' --data-binary @- \
  'https://tk.enderrealm.com/api/verification_reports?project=<project>'
```

`tk verify --json` prints the ticket's ID bare, and the same bare ID can name a ticket in
several projects. With `?project=`, a bare `id` is qualified with that project, and a
qualified `id` in another project is `400 bad_request`. Without it, a bare `id` is looked up
in every project, and one found in more than one is `422 refused` (`ambiguous ID … found in
projects: …`); a qualified `id` needs no `project`.

A hand-built report needs only the fields below:

```json
{
  "id": "loom/reported-4c1e",
  "acceptance_id": "a1f3…",
  "candidate": "0123abcd",
  "dir": "/Users/dev/worktrees/reported",
  "results": [
    {"criterion": "the marker is written", "command": "touch /tmp/ran", "status": "pass", "exit_code": 0},
    {"criterion": "the docs read well", "status": "unverified"}
  ]
}
```

`acceptance_id` is `ticket_criteria`'s (or the report's), `dir` the directory the commands ran
in, `candidate` (optional) the caller's name for what was under test, `implementation`
(optional) the project `dir` is a checkout of. `results` is one per criterion in
`ticket_criteria`'s order, each in the verify report's result shape; `status` is `pass`,
`fail`, `refused`, `unverified` or `waiting`, and `exit_code` and `output` are recorded. The
criterion text is the ticket's own. `summary`, `ok`, `context`, `record_error` and a result's
`output_file` and `argv` are accepted and not recorded: the summary is derived again, and the
rest describe the caller's machine. A [delegate](#delegates) may add `source`, and the write is
attributed to `<caller>/<source>`; from any other caller it is `400`. `id`, `acceptance_id` and
`dir` are required; any other field is `400`.

A run of one criterion — `tk verify --criterion <n>` — adds `criterion=<n>` to the query,
1-based in `ticket_criteria`'s order, and carries that criterion's one result. `acceptance_id`
is still the whole contract's and is checked as above; the record holds that criterion alone,
as a local `tk verify --criterion` writes it. A value that is not a positive integer is `400
bad_request`; one past the last criterion, or a count of results other than one, is `422
refused`.

Answers the verify report (`id`, `dir`, `acceptance_id`, `candidate`, `summary`, `ok`,
`results`). Criteria that changed since `acceptance_id` was read are `409 criteria_changed`
and nothing is recorded; a count of results other than the criteria's (one, with `criterion`)
is `422 refused`; an
unknown ticket is `404 not_found`, and one whose file cannot be read is `422 unreadable`.

### `GET /api/events`

Server-Sent Events, one `revision` event per revision of the graph. The event's `id` is the
snapshot token:

```
id: 22555c467591304847d4459d42f2e45cb284d2935518b3115fd1052e1f9b6c4b
event: revision
data: {"snapshot":"22555c467591304847d4459d42f2e45cb284d2935518b3115fd1052e1f9b6c4b","complete":false}

```

The current revision is sent at connect, unless `Last-Event-ID` already names it; after that,
an event is sent whenever the revision changes — at once after a write through `/api`, and
within a second for a write by anything else (the CLI, `tk serve`, a hand edit). A write that
fails changes no file and sends nothing; several writes close together may arrive as one
event. Events carry no diff: on every event, on reconnect, and after any gap, re-read what is
needed (`ticket_list`, `ticket_show`, `/api/graph`). The stream ends when the server stops or
the store cannot be read; reconnect with `Last-Event-ID`, and a `503` means the store is still
unreadable.

## `/mcp`

The same tools over MCP's streamable HTTP transport, for an agent that speaks MCP rather than
REST. A client opens a session with an `initialize` POST to `/mcp`; the session lives until
the client deletes it (`DELETE /mcp` with its `Mcp-Session-Id`), it expires or the server stops.
Sessions are independent: one session's project, calls and disconnect change no other's.

**Expiry.** A session idle for 24 hours is closed, so one whose client crashed or lost its
network does not stay on the server. The time runs from the end of its last POST and not while
one is being answered, so a long call is never cut off. A standing GET stream is not activity: a
session that only holds one open expires, and the stream ends with it. After that the
`Mcp-Session-Id` answers `404`; the client opens a new session with `initialize`.

**Authentication.** Every request (initialize, each call, the GET stream, DELETE) carries the
bearer token, as on `/api`, and one without a token naming a configured client is answered
`401` before MCP sees it. A session answers only the caller that opened it: another configured
caller presenting its `Mcp-Session-Id` is answered `403`, and an unknown, closed or expired ID
`404` (plain-text bodies from the MCP layer). Writes are attributed to the caller, whatever the
client calls itself in `initialize`, and a [delegate](#delegates)'s `source` to `<caller>/<source>`.
`repo`, and a `source` `/api` would refuse, are refused as a tool error with the same message.

**Project.** A client supplies its project as the `project` query parameter of the URL it opens
the session with, `https://tk.enderrealm.com/mcp?project=warp`. That is the session's default
project for its lifetime, the one `tk serve` takes from the directory it starts in: listings
and creates default to it, and a bare ticket ID in `id`, `dep_id` or `target_id` names a ticket
there. An explicit `project` argument overrides the default for that call, and a qualified
`project/id` always names that ticket, `_root/…` included. `_root` is accepted as a session's
project; a project the store does not hold, or a value that is not a bare name, is `400
bad_request` at initialize. Without `project` a session has no default: listings cover every
namespace, a create names its `project` or is refused, and a bare ID is looked up in every
project, where one found in more than one is refused as ambiguous. The server's working
directory and other sessions never supply one; to be sure which ticket a call names, qualify
the ID.

**Not offered.** `ticket_verify`, `ticket_verify_status` and `ticket_verify_cancel` are not in
`tools/list`, and a call to one is an error: nothing on the server runs checkout commands for a
remote session. Verify where the code is, through the `tk serve` adapter below or `tk verify`,
either of which records the run through `/api/verification_reports`. `ticket_store_info`'s
`verify_policy` is the server host's.

**Results.** A tool's result is exactly what `tk serve` and `POST /api/<tool>` return. A refusal
is the tool result with `isError: true` and the message `/api` carries in `error`, so the stable
prefixes apply: `precondition conflict:`, `claim conflict:`, `action conflict:`,
`snapshot changed:`. A POST that carries a request is answered as `application/json`, never an
event stream, so a client's bound on an event stream line does not limit a result.

**Recovering a lost reply.** A reply lost with its connection does not say whether the call
landed, so re-read before retrying: `ticket_show` the ticket, and decide against the
`precondition` it returns. A write that must land once is held to a read: `ticket_edit` and
`ticket_apply_action` with that `precondition` refuse a second application with `precondition
conflict:`, and `ticket_apply_action` with the same `action_id` (or `ticket_discover` with the
same `finding_key`) and content answers `replayed: true` and applies nothing twice. A
verification started through the adapter is recovered with `ticket_verify_status` and the
ticket `id`, never another start. A session the server no longer has answers `404`, before any
tool runs; open a new one and send the call again. The adapter below does both itself.

### `tk serve` in hosted mode

On a machine whose `~/.ticket/config.yaml` names `server` (README, Hosted mode), `tk serve` is a
stdio adapter onto `/mcp`, so an agent configured with `tk serve` keeps its tools. It opens a
session for the project its working directory resolves to (this machine's config, the git
remote or the directory name) when the server holds that project, and for none otherwise,
sending the token from `server_token_file` in the `Authorization` header alone. Every tool the
session offers is forwarded with its name, schema and result unchanged. `ticket_verify`,
`ticket_verify_status` and `ticket_verify_cancel` run in the adapter: the ticket is read from the
server, the commands run in this machine's registered checkout, or with `dir` a further one its
`verify_checkouts` names or a linked worktree of either, under this
machine's `verify_timeout`, and the report is recorded
through `/api/verification_reports`. The result names the directory and the `acceptance_id`.
Jobs belong to the adapter's stdio session: `ticket_verify_cancel` stops one, and a disconnect
stops them all. `ticket_store_info`'s `verify_policy` is this machine's. The adapter holds no
store and runs no sync or journal watch.

A server restart, or the session's expiry after 24 idle hours, loses the adapter's session and
not the adapter. The next call opens a new session for the same project and is sent on it, once,
because the server ran nothing for it. A call the server may have run is never sent again: it
fails, and is recovered as a lost reply (above). A call made while the server is down fails and
is not queued. The tools offered stay those listed when `tk serve` started.
