# Weaver

Weaver opens to the decisions waiting on a person. From a decision, follow the job or its ticket, then return to the same queue. Projects gives the complementary view of what can move across repositories. Ticket owns the browser app, including every screen that reads another service.

The implementation epic is `ticket/build-weaver-unified-e6dc`. This document describes the target experience. The delivery table below tracks the pieces separately.

## Workspace

The W and Weaver wordmark return to Inbox. The header stays visible and holds workspace search (`/`), the running tk release, last successful refresh, Settings and New ticket. The release is its tag and how long ago it went live on its host, such as “v8.19.0 · updated 3 days ago”. A build that is not a release says so and shows no tag. “Tickets read” and its time describe the data on screen, and keep their words at every width so the two are not confused. During a failed refresh it stays at its previous value. Show partial reads with their diagnostics, connection loss with a retry, an expired credential with a way to reconnect, and a true empty result with its applicable action.

Settings lives only in the header. Preview Light or Dark and revert on dismissal. Remember the saved appearance and server URL in this browser. Default to the origin serving the app. Save each token in localStorage under Weaver’s own origin when it first works, and reconnect from it on load. Keep the Shuttle token with the Shuttle origin it was entered for, and drop it before any request when the server names another. Disconnect removes both, and Disconnect Shuttle removes Shuttle’s. A 401 removes the Ticket token and a refusal by Shuttle removes Shuttle’s. A failed read, a timeout and a change of server remove neither. Text beside each token field says where it is kept and how to remove it. Anyone using the unlocked browser profile can read the saved tokens.

The server sends a Content-Security-Policy with the page and its assets, so markup that gets past an escape cannot run as script and take the tokens. Keep scripts in files under `/web/`, attach handlers in code and load nothing from another origin. Inline style attributes are allowed.

Reuse the service’s caller policy. Changing servers also changes the scope of local preferences and clears the previous records.

The rail groups Inbox, Projects, Activity and Scratch pad above Planning (Tickets, Epics, Books), Execution (Runs, Sessions), Quality (Test, Observers, Knowledge) and Operations (Metrics). Kanban belongs to Tickets and Board to Runs. The Projects heading in the rail includes manage and find controls. Reserve plus signs for creation. A compact rail expands when space is tight.

### Navigation and selection

- Work pages share a title and matching count, page actions and layout controls. Order the toolbar by project, search, filters, sort key, direction and reset. Sortable headers and direction controls reflect each other. A narrow screen keeps the project and search near the top and groups secondary filters.
- In a horizontal split the list always sits on the left and detail on the right. In a vertical split the list sits above detail. Hiding detail keeps selection. Phones open the selected record with a path back. Preserve search, filters, scroll and selected ID across layout switches and linked records. Support row selection by keyboard.
- A title opens the record. A ticket ID copies its fully qualified value, including abbreviated IDs and references in text. A separate control copies a reopenable link such as `#tickets/ticket/build-weaver-unified-e6dc`. Resolve the exact namespace, including `_root`. Offer to select an unselected project before revealing a linked record. Archived projects must first be restored in Projects.
- The selected set governs the rail, workspace search, forms, linked records, decisions, charts, lists and counts. An authored description can mention another project. Evaluate dependencies and derived epic state against the entire graph. Keep a scoped progress count separate from that authoritative state.

### Projects

| Initial group | Selected projects in order |
| --- | --- |
| Weaver | ticket, warp, loom, weft |
| Operations | shuttle, ghostwheel, storage |
| Ungrouped | Root (`_root`), village2, snag |

Initialize only namespaces the service has. Other namespaces begin unselected. Projects shows all non-archived cards with **New group** and **Manage projects**. Search belongs in the manager and the rail. The card grid preserves manual order and has no sort or filter toolbar.

Use the same named groups in the grid and the rail. Drag to reorder within a group or move across groups. Keep the full card in place during an in-group drag and switch to a compact representation only after leaving that group. Also offer move controls. Support creating, renaming and collapsing groups. A removed group releases its projects to Ungrouped. Unpinning hides a project from the workspace. Archiving hides it from the grid too. Restore returns it to its group unselected. Preserve size and scratch entries through a move, archive and restore.

Each card has its own Auto, Compact or Large choice and a divider toggle. Auto uses available width. Both sizes have Backlog, Ready and Needs testing status counts, availability and velocity. **Ready** means the server has a frontier ticket, **Blocked** means there is blocked work but no frontier, and **No frontier** covers the remainder. A Ready status alone cannot establish availability. Large cards add active epic count and progress, the first runnable ticket by priority then ID, and run activity and cost when available. A project without a frontier offers a relevant drill-down instead.

| Seven-day measure | Calculation |
| --- | --- |
| Opened | Tickets created during the trailing seven days |
| Closed | Tickets completed as `done` during that window, excluding `closed` dispositions |
| Closed vs backlog | Completed in the window divided by current backlog |
| Opened vs closed | Created in the window divided by completed in the window |

Show percentages to at most one decimal place. A zero denominator displays an em dash. Drill-downs use the same timestamp and set as the card.

## Decisions and records

**Inbox** follows Bobbin’s decision model. Start with unresolved job questions, then sort by ticket priority, decision type, time waiting and stable ID. A job needing an answer takes precedence over a test, then a report, then ordinary grooming. Suppress grooming during active execution and avoid double-counting proposals. Omit epics and generic tasks from ordinary grooming. Later moves an item to the end and can be filtered or reversed. The current revision controls review receipts. Link separately to the run and ticket.

| Decision | Detail and outcome |
| --- | --- |
| Answer | Read the parked job, retain a response draft, choose an answer and send optional instructions. Wait for the host result. |
| Test | Show the exact manual steps. Pass needs every step checked. Fail needs the affected steps and a note. A pass completes the ticket and a failure returns it to Ready. |
| Report | Compare source and proposal. Keep retains the backlog, Rework sends feedback, Promote uses the reviewed revision. Never imply unsaved corrections were applied. |
| Grooming | Review criteria and related work. Keep locally, mark a backlog item Ready or acknowledge the current Ready revision. Marking ready does not launch work. |

**Tickets** has a distinct ID column at wide widths. Narrow rows retain the ID under the title. The default list includes active and recently finished tickets. Detail covers description, design, criteria, history, tests, relationships and available evidence. New and Edit use the same authoritative checks as other clients. Keep input visible on a conflict and require the operator to reconcile with the current revision. Kanban preserves the list controls and orders columns **Testing, Open, Ready, Backlog, Done, Closed**. Drag or choose a permitted status. Epic state follows children.

**Test** includes all selected testing tickets with instructions and the same decision controls as Inbox. **Epics** groups by actual parent only and opens the member list in Tickets. **Books** follows the epic’s namespace and displays source, ordered phases, steps, exit criteria and the author’s note. Label out-of-epic steps and exclude them from progress.

**Runs** lists every attempt. Its board shows the latest attempt per ticket across Work, Review, Verify and Land. A job opens its summary, review rounds, execution, output and telemetry. Distinguish waiting, failed and stalled work. **Sessions** follows worker and reviewer sessions to tool use, delivery state and related records. **Observers** lists questions and their readings using the linked ticket or, when absent, the notebook’s project.

**Knowledge** shows evidence, source sessions and comparison with existing truths. Support validation, skip, rejection, restoration, editing and copying to universal. Filing a proposal requires a duplicate check and a choice to add evidence or create a backlog ticket. **Activity** drills from intervals into events. **Metrics** drills from agent to project to the attempts behind the totals. Unknown costs and missing coverage stay visible.

**Scratch pad** starts empty. Drag any ticket onto the rail entry or use its bookmark or the picker. One entry per qualified ID holds a browser-local comment and edit time. The comment is private to the pad and never enters ticket history. Reordering a filtered set swaps only the matching slots. Sorting preserves saved order until a drag adopts the displayed order. Support touch, move commands and undo removal.

## Visual foundations

Open the [interactive design reference](design-system.html) from a checkout to search, preview and copy tokens without a server. [The shared stylesheet](../../internal/server/web/tokens.css) is the source of truth. Use the same tokens for both themes, including dialogs, empty states, feedback and drag targets. The dark theme is selected by `data-theme="dark"` on the document element. Theme preview must cover the entire workspace.

| Element | Shared roles |
| --- | --- |
| Shell | `--canvas`, `--surface`, `--height-header`, `--width-rail`, `--page-gutter` |
| Type | `--font-sans` for controls and prose, `--font-mono` for identifiers, `--heading-size`, `--detail-size`, `--data-size`, `--id-size` |
| Controls | `--control-height`, `--control-radius`, `--toolbar-gap`, `--action-fill`, `--focus-ring` |
| Readers and tables | `--panel-border`, `--panel-padding`, `--row-divider`, `--row-hover`, `--row-selected`, `--selection-bar` |
| States | `--status-*` for labeled states, `--positive`, `--warning`, `--negative` for outcomes, `--plot-*` for charts |

Use text or an icon alongside color. Expose button names and sort direction, keep keyboard focus visible and honor reduced motion. Verify long titles, duplicate bare IDs, empty projects, missing providers and partial reads at desktop, phone and landscape widths in both themes. Use synthetic fixtures for checks. Never ship the offline preview’s captured tickets, sessions or example decisions.

## Delivery and ownership

Start locally after `ticket/let-delegate-client-0405` has landed. Embed the app in `tk server` at `/`. Use the same [API](../api.md) and qualified identifiers as other Ticket clients. Read a consistent summary of the live graph, then load the selected record on demand. A failed read must never create a substitute store. A provider that has no data connection cannot show sample results or simulated actions.

| Area | Implementation ticket | Source |
| --- | --- | --- |
| Design and tokens | `ticket/record-weaver-design-1d9e` | Design reference |
| Workspace, live Inbox and navigation | `ticket/serve-weaver-dashboard-e8c7` | tk server |
| Project cards, selection and groups | `ticket/build-weaver-project-d109` | Ticket graph and browser |
| Ticket explorer and shared layouts | `ticket/complete-weaver-ticket-8efd` | Ticket graph and detail |
| Create, edit and grooming | `ticket/create-groom-ticket-04c0` | Ticket mutations |
| Kanban | `ticket/add-six-column-9d83` | Ticket mutations |
| Test and manual results | `ticket/handle-manual-ticket-26ed` | Ticket actions |
| Epics | `ticket/browse-weaver-epics-896c` | Ticket graph |
| Scratch pad | `ticket/add-private-reorderable-2b8c` | Browser storage |
| Shuttle connection | `ticket/connect-weaver-existing-0a39` | Shuttle v2 discovery |
| Runs and Board | `ticket/build-weaver-runs-2077` | Shuttle jobs and questions |
| Unified decisions | `ticket/unify-job-answers-a9f2` | Ticket and Shuttle |
| Books | `ticket/show-project-books-7feb` | Shuttle books |
| Observers | `ticket/inspect-observer-questions-e6f0` | Shuttle notebooks |
| Sessions and reviews | `ticket/join-loom-sessions-452e` | Loom and Shuttle |
| Activity and Metrics | `ticket/build-weaver-activity-bb0a` | Loom reports |
| Knowledge | `ticket/review-loom-knowledge-c93d` | Loom knowledge and Ticket |
| End-to-end acceptance | `ticket/verify-complete-weaver-c240` | All configured sources |
| Session summaries | `loom/expose-loom-session-5672` | Loom |
| Knowledge review contract | `loom/expose-scoped-loom-244b` | Loom |

The two Loom items supply missing data and review operations. Shuttle already serves the v2 interfaces for jobs, questions, books and observers. Report rework and corrected promotion depend on `shuttle/carry-reviewer-instructions-3108` and `shuttle/apply-corrected-grooming-8ba7`. Bobbin provides the decision model.

NextBoard runs beside the dashboard for a temporary compatibility period that ends after `nextboard/verify-books-next-70ac`. The epic [`_root/retire-tk-ui-eaa0`](../ui-migration.md#tracking-tickets) tracks all four retirements: `tk ui`, `loom ui`, Bobbin and NextBoard. [Moving to the tk dashboard](../ui-migration.md) lists the route to use for each job until its replacement is confirmed.

Hosted acceptance stays with `ticket/provide-browser-ticket-46d1`, after `ticket/activate-hosted-tk-7eda`. Local dashboard work neither activates a production store nor cuts over clients.
