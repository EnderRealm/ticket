# Moving to the tk dashboard

The tk dashboard (Weaver, served by `tk server`) is the planned replacement for four interfaces:
`tk ui`, `loom ui`, Bobbin and NextBoard. **It is released, but no replacement is confirmed yet.**
Until a row below is confirmed, use its "Route today".

- `tk ui` is gone. [v8.11.0](https://github.com/EnderRealm/ticket/releases/tag/v8.11.0) removed it
  in `ticket/remove-tk-ui-5fb2`. Its jobs moved to the CLI, the MCP tools and Weft.
- `loom ui`, Bobbin and NextBoard are still supported.

Ticket statuses change, so this page names the ticket that tracks each outcome instead of its
status. Read one with `tk --project <project> show <id>`, for example
`tk --project _root show retire-tk-ui-eaa0`.

## Tracking tickets

The epic `_root/retire-tk-ui-eaa0` covers all four retirements.
`_root/confirm-installed-dashboard-18e2` closes it out with one dated record.

| Surface | Replacement confirmed by | Removed by |
| --- | --- | --- |
| `tk ui` | `ticket/provide-browser-ticket-46d1` (ticket management) | `ticket/remove-tk-ui-5fb2`, shipped in v8.11.0 |
| `loom ui`, `loom tui`, `--run <id>` | `loom/prove-dashboard-replace-7848` | `loom/remove-loom-ui-7d57` |
| Bobbin on a phone | `bobbin/verify-bobbin-s-9c07` | `bobbin/retire-bobbin-s-fed0` |
| NextBoard | `nextboard/verify-books-next-70ac` | `nextboard/retire-nextboard-releases-77b4`, `ingress/remove-nextboard-upstream-ae58` |

## What counts as a replacement

| Stage | Where | What it proves |
| --- | --- | --- |
| Offline design | [Weaver](weaver/README.md) and its [design reference](weaver/design-system.html) | The intended behavior. Nothing in it reads or changes a real ticket. |
| Local build | `tk server` built from `master` | The code works on one machine. It is not released, hosted or tried by an operator. |
| First hosted ticket editor | `ticket/provide-browser-ticket-46d1`, after `ticket/activate-hosted-tk-7eda` and `ticket/create-groom-ticket-04c0` | Ticket management works at `https://tk.enderrealm.com/`. It says nothing about jobs, books, sessions, knowledge or phone decisions. |
| Confirmed replacement | The "confirmed by" ticket above is `done`, with a dated record naming the deployed build | That surface's journeys work live. It says nothing about the other surfaces. |

A screenshot, a merged change or a ticket in `testing` is not a confirmed replacement.

Ticket management is **released** as of v8.16.0 (2026-12-27): search across projects and Root, epics
with their members, creating and editing a ticket, review of a conflicting edit, and moving a backlog
ticket to ready. Its live check on the hosted site is still to be recorded on
`ticket/provide-browser-ticket-46d1`.

The rows below for `loom ui`, Bobbin and NextBoard, except for approving grooming, still describe the
local build of 2026-12-25. Later releases added pages for them.

### Evidence, 2026-12-25

| Check | Result |
| --- | --- |
| Installed tk: `tk --version`, `tk ui`, `tk help` | 8.15.0. `tk ui` exits 1 with `unknown command "ui"`. Help lists no `ui`. |
| Candidate at `b56863c`: `go run . ui`, `go run . help` | The same: exit 1, `unknown command "ui"`, no `ui` in help. |
| Installed tk: `tk server --help` | `unknown command "server"`. The dashboard is in no release up to 8.15.0. |
| `curl https://tk.enderrealm.com/healthz` on the Studio | The name did not resolve, and nothing listened on the server's port. |
| Candidate `tk server` on a throwaway store | `/` returned Weaver. `/api/dashboard` returned 401 without a token and the three test tickets with one. No browser was opened. |
| Candidate tk in hosted mode, against that server | The CLI and MCP routes in [the hosted-mode table](#cli-routes-in-hosted-mode) behaved as listed. The other tk commands in the checklist ran. |
| The launchd check under [What must stay running](#what-must-stay-running) | No label missing. `https://next.enderrealm.com/` returned 200. |
| Installed Loom: `loom --version`, `loom ui --help` | 1.15.0, with the `tui` alias and `--run`. The interface itself was not opened. |
| `loom run-report --run <id>`, one declared ID and one `transcript:` ID | Exit 0 for both, with the matching run in the JSON. |
| Bobbin on a phone | Not checked. |

## Checklist

**No live check in these tables has been performed.** Run each one on the hosted dashboard, with
tickets, jobs and candidates set aside for testing. Record the build shown in the header, the IDs
used and the result on the tracking ticket. A failed or skipped check keeps today's route.

"Missing" means the dashboard has no code for it. "Local build" means the code is on `master` only.
"Released" means it ships in the release named, not that its live check has been performed.

### CLI routes in hosted mode

Once a machine's `~/.ticket/config.yaml` names a `server`, tk runs in
[hosted mode](../README.md#hosted-mode-server), which is in no release up to 8.15.0. There it
refuses the commands below. The `ticket_*` tools are MCP tools, served by `tk serve`. The other tk
commands in the checklist run in both modes.

| Refused | Use instead |
| --- | --- |
| `tk search` | `ticket_search` |
| `tk link` | `ticket_link` |
| `tk delete` | `ticket_delete` |
| `tk dep tree` | `tk show`: its Blockers section lists the direct ones. Repeat on each for the chain. |
| `tk move` | **No route yet, and no MCP tool.** `ticket/give-ticket-moves-a601` must add one or record that moves are dropped. Until then `tk move` works only in local mode, the only mode in releases up to 8.15.0. For a misfiled ticket on a hosted machine, `tk create` a new one in the right project and close the original with `tk edit <id> --status closed`. That is a new ticket: notes and history stay on the old one. |

### `tk ui`

| Journey and data owner | Route today | Dashboard destination | Live check and pass | Tracked by |
| --- | --- | --- | --- | --- |
| Find a ticket across projects (tk) | `tk search --all-projects <query>`, `tk ls --all-projects --status backlog`, `ticket_search` and `ticket_list` with `all_projects=true`, Weft | Tickets and workspace search. Released in v8.16.0. | Search a word used in two projects, open one result and run `tk --project <project> show <id>`. Pass: same qualified ID, status and criteria. | `ticket/provide-browser-ticket-46d1` |
| Groom across projects: create, edit, set priority, move to ready (tk) | `tk create`, `tk edit`, `ticket_create`, `ticket_edit`, Weft | New ticket, Edit and Mark ready. Released in v8.16.0. | In the browser, create a test ticket in a second project, set its priority and mark it ready. Run `tk --project <project> show <id>`. Then open an edit, change the ticket with `tk edit`, and save. Pass: `tk show` has the ticket in that project with the priority and `ready`. The late save is refused and keeps your text. | `ticket/create-groom-ticket-04c0`, then `ticket/provide-browser-ticket-46d1` |
| Browse epics, including Root (tk) | `tk --project _root ls -t epic`, `tk ls --all-projects --all --parent <project/id>` | Epics page, and the members listed in ticket detail. Released in v8.16.0. | Select every member's project, then open `_root/retire-tk-ui-eaa0`. Pass: same members and statuses as the `--parent` listing. | `ticket/browse-weaver-epics-896c` |
| See what waits on a person (tk) | `ticket_inbox` with `all_projects=true`, Weft's Inbox | Inbox. Released in v8.16.0: it lists ticket questions, tests and grooming, and acts on tests and grooming. | Compare with `tk ls --all-projects --status testing`. Pass: each testing ticket in the selected projects appears once. | `ticket/unify-job-answers-a9f2` |
| Add a note, link, move or delete (tk) | `tk add-note`, `tk link`, `tk move`, `tk delete`. In hosted mode, see [the routes above](#cli-routes-in-hosted-mode). | None planned. The CLI and MCP tools stay, as the epic records. | Add a note to a test ticket and link it to another. Move a third and delete a fourth, neither linked to anything. Run `tk show` after each. Pass: the note and link appear, the moved ticket opens under its new ID and its old one reads `closed`, and the deleted one is not found. In hosted mode the move fails: record the gap. | `_root/retire-tk-ui-eaa0`. For moving in hosted mode: `ticket/give-ticket-moves-a601`. |
| Start `/work` or capture an idea (the checkout) | `/work <project/id>` or `/brainstorm` in the checkout, or launch in Weft | None planned. Marking a ticket ready does not launch work. | Launch a test ticket from Weft. Pass: one run starts, in that ticket's repository. | Dropped in `ticket/remove-tk-ui-5fb2` |

### `loom ui`

`loom tui` is the same command. Keys are pressed inside it.

| Journey and data owner | Route today | Dashboard destination | Live check and pass | Tracked by |
| --- | --- | --- | --- | --- |
| Projects, sessions and unshipped data (Loom, with ticket counts from tk) | `loom ui`. For health only: `loom status`, `loom project-state`. | Sessions. Missing, and Loom has no session listing for it to read yet. | Open one session in both. Pass: same session ID, agent, start, tool use and delivery state. | `loom/expose-loom-session-5672`, `ticket/join-loom-sessions-452e` |
| The last 24 hours (Loom and tk) | `loom ui`, then `a`. For one project: `loom synthesis-input --project <project> --since 24h`. | Activity. Missing. | Compare the same 24 hours. Pass: same sessions, commits and tickets, or a recorded decision to drop one. | `ticket/build-weaver-activity-bb0a` |
| Run detail: outcome, reviews, time, tokens and cost (Loom) | `loom ui --run <id>`, or `w` for recent runs. Without the interface: `loom run-report --run <id>`. | Runs, Sessions and Metrics. Missing, with no link that opens a run by ID. | Look up a declared run ID and a `transcript:<agent>:<session>:<turn>` ID in both. Pass: same ticket, attempt, outcome and reviews as `loom run-report`. Missing telemetry reads as missing, not zero. | `ticket/build-weaver-runs-2077`, `ticket/join-loom-sessions-452e`, `ticket/build-weaver-activity-bb0a` |
| Decide on knowledge: promote, reject, skip, edit, copy to universal (Loom's knowledge store) | `loom ui`, then `c`. There is no other reviewed route: `loom knowledge write` applies a prepared plan with no review step. | Knowledge. Missing. | Promote one test candidate and reject another, then run `git -C ~/.loom/knowledge log -2`. Pass: one commit per decision, and both files are where Loom expects them. | `loom/expose-scoped-loom-244b`, `ticket/review-loom-knowledge-c93d` |
| File a ticket candidate after a duplicate check (Loom, then tk) | `loom ui`, then `c`, then `p` | Knowledge. Missing. | Add a test candidate to an existing ticket. Pass: one new note, no new ticket, and the candidate is under `_candidates/_filed/`. | `ticket/review-loom-knowledge-c93d` |

`loom/prove-dashboard-replace-7848` records the result for every row.

### Bobbin on a phone

Weft's Mac and iPhone apps use the same Shuttle host and are the second route for these decisions.

| Journey and data owner | Route today | Dashboard destination | Live check and pass | Tracked by |
| --- | --- | --- | --- | --- |
| Answer a parked job (Shuttle) | Bobbin, Weft | Inbox and Runs. Missing: the local Inbox shows questions stored on tickets, not job questions. | Answer a parked test job on the phone. Pass: the job resumes once, and Weft shows the answer. | `ticket/build-weaver-runs-2077`, `ticket/unify-job-answers-a9f2` |
| Record a manual test (tk, through Shuttle) | Bobbin, Weft, `tk pass`, `tk fail --check <n> --note <text>`, `tk retest` | Test and Inbox. Local build shows the steps. Recording a result: missing. | Pass one ticket and fail another, then retry the send. Pass: `tk show` reads `done` and `ready`, with the failed check and note recorded once. | `ticket/handle-manual-ticket-26ed` |
| UX evidence: compare before and after pictures, mark a spot, fail with it (pictures in Folio, result in tk) | Bobbin. Weft shows the pictures. | Missing, and **no dashboard ticket covers comparing or marking pictures**. The local build does not show a ticket's attachments. | Fail a test from a marked picture on the phone. Pass: another client shows the failed check, the note and the same picture. | `bobbin/verify-bobbin-s-9c07` must link a fix or record a decision |
| Review a groomed report: keep, rework, promote (Shuttle and tk) | Bobbin, Weft | Inbox. Missing. | Rework one test report with a note and promote another. Pass: the first returns revised, and `tk show` reads `ready` for the second. | `ticket/unify-job-answers-a9f2`, `shuttle/carry-reviewer-instructions-3108`, `shuttle/apply-corrected-grooming-8ba7` |
| Approve grooming (tk; "reviewed" marks stay on the phone) | Bobbin, Weft, `tk edit <id> --status ready` | Inbox. Released in v8.16.0: Mark ready and Keep in backlog. | Mark one test ticket ready and keep another. Pass: `tk show` reads `ready` for the first and is unchanged for the second. | `ticket/create-groom-ticket-04c0`, `ticket/unify-job-answers-a9f2` |
| Report something new with a screenshot (Snag intake on Shuttle, then tk) | Bobbin's **+**, Weft's Report sheet | Missing, and **no dashboard ticket covers screenshot intake**. New ticket is a separate path. | Send one report, then retry it. Pass: one receipt and one backlog ticket. | `bobbin/verify-bobbin-s-9c07` must link a fix or record a decision |
| Drafts and uncertain sends (Bobbin, on that phone only) | Bobbin | Draft recovery for new answers: missing. Bobbin's own drafts never transfer. | Before leaving Bobbin, send or copy out every draft and retry every item marked "Awaiting receipt". Pass: none remain, and each report appears once in tk. | `ticket/unify-job-answers-a9f2`, `bobbin/verify-bobbin-s-9c07` |

`bobbin/verify-bobbin-s-9c07` records the result for every row, and the decision on Bobbin's five
backlog ideas.

### NextBoard

| Journey and data owner | Route today | Dashboard destination | Live check and pass | Tracked by |
| --- | --- | --- | --- | --- |
| Follow a book: progress, phases, steps (documents in Warp, tickets in tk) | NextBoard | Books. Missing. | Open a book that spans projects in both. Pass: same phases, step order, ticket statuses and progress. | `ticket/show-project-books-7feb` |
| Pick the next ticket for each repository (tk) | NextBoard, `tk --project <project> frontier` | Projects. Local build: it shows the first frontier ticket in the whole project. NextBoard considers only what the shown books need. | Compare three repositories with `tk frontier`. Pass: no blocked or already running ticket is offered, and each difference from NextBoard is explained. | `ticket/show-project-books-7feb`, `nextboard/verify-books-next-70ac` |
| See what is blocked, and by what (tk) | NextBoard, `tk --project <project> show <id>`. For the whole chain: `tk --project <project> dep tree <id>`, in local mode only. | Tickets, filtered to Blocked. Local build. | Open a ticket blocked from another project and run `tk --project <project> show <id>`. Pass: "Blocking dependencies" matches the Blockers section, except that `tk show` also lists a `closed` dependency. Land the blocker and refresh: the ticket is no longer blocked. | `nextboard/verify-books-next-70ac` |
| Notice running and stopped runs that need you (Loom run records, Claude Code transcripts, Shuttle questions) | NextBoard | Runs, for Shuttle jobs. Missing. **No dashboard ticket covers a terminal `/work` session waiting for a reply.** | Park one Shuttle job and leave one `/work` session at a question. Pass: both are counted as needing you, and each leads to where you answer. | `ticket/build-weaver-runs-2077`. `nextboard/verify-books-next-70ac` must resolve the terminal case, with `nextboard/show-stopped-work-bc75`. |
| Hide a book on every device (NextBoard's `hidden.json`) | NextBoard | Missing, and **no dashboard ticket covers it**. Unpinning a project in Weaver hides the project, in that browser only. | Copy the hidden set to the ticket. Pass: the record matches `~/.nextboard/hidden.json`, and the file is unchanged. | `nextboard/verify-books-next-70ac` must record a decision |
| Trust that the board is current, on a phone too (each source above) | NextBoard | Header time and failed-read warning. Local build: it updates only on load or Refresh. | Cut the connection and refresh, on a phone and a desktop. Pass: the page says the read failed and keeps the time of the last good one. | `nextboard/verify-books-next-70ac`, with `nextboard/hosted-mode-re-844b` and `nextboard/fit-board-header-bcdc` |

## What must stay running

| Keep | Until |
| --- | --- |
| `tk`, `tk serve` and the ticket store | Permanent. |
| Loom's receiver, summarizer, extractor, shipper and updater | Permanent. Only the interactive command is being retired. |
| Shuttle, Weft, Snag intake, Folio and the shared Caddy | Permanent. Other clients use them. |
| A Loom release that has `loom ui` | `loom/prove-dashboard-replace-7848` is done and `loom/remove-loom-ui-7d57` ships. |
| Bobbin on the phone that holds its drafts | `bobbin/verify-bobbin-s-9c07` is done. |
| `com.nextboard.server` and `com.nextboard.updater` | `nextboard/verify-books-next-70ac` is done, then the stop procedure from `nextboard/retire-nextboard-releases-77b4`. The updater restarts a stopped server, so it stops first. |
| The `next.enderrealm.com` route | `ingress/remove-nextboard-upstream-ae58`. |

Check on the Studio:

```bash
for job in com.loom.receiver com.loom.summarizer com.loom.extractor com.loom.shipper \
  com.loom.updater com.shuttle.daemon com.shuttle.daemon-watchdog com.shuttle.updater \
  com.ingress.caddy com.nextboard.server com.nextboard.updater \
  com.enderrealm.weft.release-builder
do
  launchctl list | awk -v job="$job" \
    '$3 == job { print; found = 1 } END { if (!found) print "MISSING", job }'
done
curl -sS -o /dev/null -w '%{http_code}\n' https://next.enderrealm.com/
```

The columns are process ID, last exit status and label. Pass:

- No line says `MISSING`.
- Every job except `com.enderrealm.weft.release-builder` shows a process ID. That one runs every two
  minutes, so between runs it shows `-`, with a last exit status of `0`.
- The route prints `200`.

Drop the two `com.nextboard` jobs and the route from the check once NextBoard is retired.

## Links to change

Change a link only after its replacement is confirmed. Rows that already have a working replacement
say so.

| Old link or command | Change to |
| --- | --- |
| `tk ui` in scripts, aliases or notes | A CLI command from the [`tk ui` table](#tk-ui). Change it now. |
| `spawn_command` in `~/.ticket/config.yaml` | Nothing. tk has ignored it since v8.11.0 and drops it on the next write. |
| `loom ui --run <id>` in `/work` summaries and notes | `loom run-report --run <id>`, which works now. `warp/replace-legacy-ui-46d0` changes the generated text, and `weft/decouple-weft-s-4694` the check that expects it. Old run notes stay as written. |
| `next.enderrealm.com` as a connectivity probe in cloud setup | The endpoint `warp/replace-legacy-ui-46d0` documents. |
| Bookmarks to `https://next.enderrealm.com/` or `http://127.0.0.1:8770` | `https://tk.enderrealm.com/`, after `nextboard/verify-books-next-70ac`. `ingress/remove-nextboard-upstream-ae58` decides what an old bookmark shows. |
| Bobbin on the phone's home screen | `https://tk.enderrealm.com/`, after `bobbin/verify-bobbin-s-9c07`. |

## Local state to preserve

Retiring an interface deletes none of this.

| State | Why |
| --- | --- |
| `~/.loom/`, including `summaries.db`, `received/`, `executions.jsonl` and `knowledge/` | Sessions, runs and knowledge decisions. The rest of Loom keeps using them. |
| Bobbin's app data on the phone | Drafts, uncertain sends and receipts. It is excluded from backup, so deleting the app loses them. |
| `~/.nextboard/hidden.json`, `token`, `bin/nextboard` and the logs | The hidden books, and what a restart needs. |
| `~/.ticket/config.yaml` | Project paths and the verify policy. |
| The browser's site data for the dashboard | Project groups, order, pins and Later. It belongs to one browser and one address, so choices made in a local trial do not reach `tk.enderrealm.com`. |

## Reversing a premature handoff

Go back to the interface that still runs. Changes already made through the dashboard are in tk, Loom
or Shuttle, so leave those stores alone.

1. Record the failed check on the tracking ticket and keep that ticket open.
2. Return to the old route:
   - **`tk ui` journeys:** use the CLI, the MCP tools or Weft. Never install a tk older than
     v8.11.0 to get the browser back. Such a build does not know the `testing` status, added in
     v8.13.0: v8.10.0 refuses every edit to a ticket in it.
   - **Loom:** run `loom ui`. If the installed release no longer has it, follow the rollback in
     `loom/remove-loom-ui-7d57`. Stop `com.loom.updater` first, or it reinstalls the newest release.
     Keep the current `~/.loom/`.
   - **Bobbin:** open it on the same phone, refresh, and settle anything marked "Awaiting receipt"
     before sending again. Weft covers the decisions if Bobbin is gone.
   - **NextBoard:** run `~/.nextboard/bin/nextboard install`. It restarts the server and the updater,
     and needs `~/.nextboard/token`. If the route was removed, restore `sites/nextboard.caddy` in the
     ingress checkout and run `make install`, which restarts Caddy for every site.
3. Put the old links back, and run the check under [What must stay running](#what-must-stay-running).

Reversing the switch to the hosted tk service is a separate procedure, in
`ticket/cut-production-ticket-97a6`.

## Trying the local build

Use a throwaway store. Without `TK_STORE_ROOT`, `tk server` syncs the real store for as long as it
runs.

```bash
go build -o tk .
TK_STORE_ROOT=/tmp/tk-sandbox ./tk server --listen 127.0.0.1:<port> --clients <file>
```

See [isolated stores](../README.md#isolated-stores-tk_store_root) and
[the clients file](api.md#the-clients-file). A local trial does not complete any check above.

## Historical references

These still mention the removed terminal interface. They are records, not instructions:

- [REDESIGN.md](REDESIGN.md), [IMPLEMENTATION_PLAN.md](IMPLEMENTATION_PLAN.md) and
  [HARNESS-DESIGN.md](HARNESS-DESIGN.md)
- [COMPARISON-FOR-TICKET.md](COMPARISON-FOR-TICKET.md) and
  [COMPARISON-FOR-TKT.md](COMPARISON-FOR-TKT.md)
- [CHANGELOG.md](../CHANGELOG.md) entries for v8.11.0 and earlier
- `.tickets.bak/` and `.claude/agent-memory/`
