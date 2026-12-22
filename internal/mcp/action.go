package mcp

import (
	"context"
	"errors"

	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The stable prefixes of the three refusals a caller has to tell apart from a
// text result: a stale precondition is re-read and decided again, an action
// conflict is a bug in the caller's action identity, and a refused transition
// is not retried at all. Exported so a surface relaying these results — `tk
// server`'s /api — can tell them apart by the same constants.
const (
	PreconditionConflictPrefix = "precondition conflict: "
	ActionConflictPrefix       = "action conflict: "
	TransitionRefusedPrefix    = "transition not permitted: "
	// SnapshotChangedPrefix opens ticket_list's refusal of a page asked for
	// against a revision the store has moved past.
	SnapshotChangedPrefix = "snapshot changed: "
	// UnreadablePrefix opens ticket_show's report of a ticket whose file
	// exists but cannot be read as a ticket.
	UnreadablePrefix = "ticket unreadable: "
)

// actionResultJSON is the response of both action tools: the ticket as the
// store holds it after the action, the receipt recorded for it, and whether
// the call replayed an action already recorded rather than applying one.
type actionResultJSON struct {
	Ticket   ticketJSON           `json:"ticket"`
	Receipt  ticket.ActionReceipt `json:"receipt"`
	Replayed bool                 `json:"replayed"`
}

// actionError maps the protocol's sentinels onto the stable prefixes and
// leaves every other failure framed by what was attempted.
func actionError(what string, err error) (*mcp.CallToolResult, error) {
	switch {
	case errors.Is(err, ticket.ErrConflict):
		return errResult("%s%v", PreconditionConflictPrefix, err)
	case errors.Is(err, ticket.ErrActionConflict):
		return errResult("%s%v", ActionConflictPrefix, err)
	case errors.Is(err, ticket.ErrTransitionNotPermitted):
		return errResult("%s%v", TransitionRefusedPrefix, err)
	}
	return errResult("failed to %s: %v", what, err)
}

type applyActionArgs struct {
	ID           string    `json:"id" jsonschema:"ticket ID"`
	ActionID     string    `json:"action_id" jsonschema:"the caller's stable identity for this action; the same id sent again with the same note, transition, commit, checks and mark returns the recorded outcome instead of applying the action twice"`
	Precondition string    `json:"precondition,omitempty" jsonschema:"the opaque precondition ticket_show reported for the state this action was decided on; omit to make no claim about the state"`
	Note         string    `json:"note" jsonschema:"the note to append; for a fail, what the person saw; for a mark, the person's word on the step, recorded on the mark"`
	Transition   string    `json:"transition,omitempty" jsonschema:"optional status transition: reopen (sets status to open; refused on an epic) or release (clears waiting_on and moves a backlog ticket to ready, leaving any other status unchanged; refused on an epic and on a ticket with no waiting_on) or finish (clears waiting_on and makes a generic ticket parked on an event done; refused on an epic, on a coding ticket, on a ticket with no waiting_on and on one already done or closed) or land (records commit; the ticket becomes testing when it has a test: criterion and done otherwise; refused on an epic) or pass (testing to done; refused on a ticket not in testing) or fail (testing to ready; requires checks; refused on a ticket not in testing) or retest (undoes the last pass or fail and returns the ticket to testing; refused once the ticket no longer holds the status and commit that test left) or mark (records mark on a generic ticket: done makes it done, not_needed closes it, failed leaves the status as it is; requires mark; refused on a ticket that is not generic) or unmark (undoes the last mark and restores the status from before it; refused when no mark stands or the ticket no longer holds the status that mark left)"`
	Commit       string    `json:"commit,omitempty" jsonschema:"the full hash a land records in outputs.commit; required for land and refused with any other transition"`
	Checks       []FlexInt `json:"checks,omitempty" jsonschema:"the criteria a fail names, as 1-based indexes among the ticket's test: criteria in order; at least one, each once; required for fail and refused with any other transition"`
	Mark         string    `json:"mark,omitempty" jsonschema:"the result a mark records: done, failed or not_needed; required for mark and refused with any other transition"`
	Source       string    `json:"source,omitempty" jsonschema:"who is applying this; defaults to the MCP client name"`
}

func registerApplyAction(server *mcp.Server, store ticket.Store) {
	addFlexTool(server, &mcp.Tool{
		Name: "ticket_apply_action",
		Description: "Apply one action to an existing ticket: append a note, optionally reopen, release, finish, land, test or mark it, and record a receipt — all in one write, so no partial action can land. " +
			"`action_id` is the caller's stable identity for the action: repeating the same id with the same note, transition, commit, checks and mark (after a lost response, a retry or a restart) returns the recorded receipt with `replayed: true` and writes nothing, whatever the ticket's state is by then; the same id with different content is refused. " +
			"`precondition` is the opaque token ticket_show reported: when given, the action lands only if the ticket is still in that state, otherwise it is refused and the ticket is left unchanged. The permitted transitions are `reopen` (sets the status to open; refused on an epic), `release` (clears `waiting_on` and moves a backlog ticket to ready, any other status unchanged; refused on an epic and on a ticket with no `waiting_on`) and `finish` (an observer's word that the event a generic ticket is parked on has happened: clears `waiting_on` and makes the ticket `done`; refused on an epic, on a coding ticket, on a ticket with no `waiting_on` and on one already done or closed), and the landing and testing ones. " +
			"`land` takes `commit`, the full hash, and records it in `outputs.commit` in place of any earlier one: the ticket becomes `testing` when it has at least one `test:` criterion, otherwise `done`; refused on an epic. `pass` moves a testing ticket to `done`. `fail` moves a testing ticket to `ready`; its `note` says what the person saw and `checks` names at least one failed criterion by its 1-based index among the `test:` criteria. Both record the test, which ticket_show returns as `last_test`, and both are refused on a ticket not in testing. `retest` undoes the last pass or fail: it removes that record and returns the ticket to `testing`, and is refused when no test stands or the ticket no longer holds the status and the `outputs.commit` that test left. " +
			"`mark` is a person's word that they finished a step of a generic ticket by hand, and `mark` names the result: `done` makes the ticket `done`, `not_needed` closes it, and `failed` leaves the status as it is, since the step stays with the person. Each requires a `note` and records the mark — result, note, `by` (the declared source), `host` (the machine that recorded it), `at` and `prior` (the status before it) — which ticket_show returns as `last_mark`; refused on a ticket that is not generic, since a coding ticket finishes by landing, and on an epic. `unmark` undoes the last mark: it removes that record and restores the status the ticket held before it, and is refused when no mark stands or the ticket no longer holds the status that mark left. " +
			"The three refusals carry stable prefixes so they can be told apart from the text: `precondition conflict:` (re-read the ticket and decide again), `action conflict:` (the action id was already used for other content — use a new id), `transition not permitted:` (the transition does not apply to the ticket as it stands). " +
			"`source` is a declared label attributing the write, recorded on the receipt and in the mutation log; it does not authenticate anyone. " +
			"Receipts live in the ticket's append-only `actions` block and replicate with it. Retries are deduplicated on one machine; two machines recording under one action id surface as a merge conflict in that block.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args applyActionArgs) (*mcp.CallToolResult, any, error) {
		var checks []int
		for _, n := range args.Checks {
			checks = append(checks, int(n))
		}
		res, err := ticket.ApplyAction(ticket.WithSource(store, sourceFor(req, args.Source)), ticket.ActionRequest{
			ID:           args.ID,
			ActionID:     args.ActionID,
			Precondition: args.Precondition,
			Note:         args.Note,
			Transition:   ticket.Transition(args.Transition),
			Commit:       args.Commit,
			Checks:       checks,
			Mark:         ticket.MarkResult(args.Mark),
		})
		if err != nil {
			r, _ := actionError("apply action", err)
			return r, nil, nil
		}
		r, err := jsonResult(actionResultJSON{Ticket: toJSON(res.Ticket), Receipt: res.Receipt, Replayed: res.Replayed})
		return r, nil, err
	})
}

type discoverArgs struct {
	FindingKey  string   `json:"finding_key" jsonschema:"the stable, project-scoped key of the finding; a retry or a concurrent call under the same key with the same content returns the ticket it already created"`
	Title       string   `json:"title" jsonschema:"ticket title"`
	Description string   `json:"description,omitempty" jsonschema:"description text"`
	Design      string   `json:"design,omitempty" jsonschema:"design notes"`
	Acceptance  string   `json:"acceptance,omitempty" jsonschema:"acceptance criteria"`
	Type        string   `json:"type,omitempty" jsonschema:"ticket type: bug, feature, epic (default: feature)"`
	Priority    *FlexInt `json:"priority,omitempty" jsonschema:"priority 0-4, 0=highest (default: 2)"`
	Parent      string   `json:"parent,omitempty" jsonschema:"parent epic ID: an epic in the same project, or a qualified project/id naming an epic in another namespace once the catalog requires cross-project-parents"`
	Tags        string   `json:"tags,omitempty" jsonschema:"comma-separated tags"`
	Project     string   `json:"project,omitempty" jsonschema:"destination namespace in multi-project mode (namespaces the ticket ID): a registered project, or _root for an idea with no repository yet"`
	Repo        string   `json:"repo,omitempty" jsonschema:"registered project name or path to repo root"`
	Source      string   `json:"source,omitempty" jsonschema:"who is filing this; defaults to the MCP client name"`
}

func registerDiscover(server *mcp.Server, store ticket.Store, defaultProject string) {
	addFlexTool(server, &mcp.Tool{
		Name: "ticket_discover",
		Description: "File a discovery: create a ticket under a stable `finding_key`, or return the ticket that key already created. The destination (`project`, `repo` or the server's default project) and the content arguments are ticket_create's; the key is scoped to the destination project, so the same key in another project is a different finding. A `project` that is not a bare name (a path separator, `.` or `..`) is refused naming the argument. " +
			"Under the key, a retry or a concurrent call with the same title, description, design, acceptance, type, priority, parent and tags returns the existing ticket with `replayed: true` and creates nothing; different content under the same key is refused with the `action conflict:` prefix, naming the existing ticket, and creates nothing. " +
			"Deduplication is exact-content by key — finding that a new discovery describes a problem an existing ticket already tracks is the caller's job (ticket_search). " +
			"`source` is a declared label attributing the write, recorded on the receipt and in the mutation log; it does not authenticate anyone. " +
			"The receipt lives in the created ticket's append-only `actions` block. Retries are deduplicated on one machine; two machines filing under one key each create their own file, and those merge cleanly when the store syncs, so once more than one ticket in the project carries the key every call under it is refused with the `action conflict:` prefix naming the claimants until an operator keeps one. A description, design or acceptance value that ends in a tool-call envelope fragment is refused rather than stored.",
	}, func(ctx context.Context, req *mcp.CallToolRequest, args discoverArgs) (*mcp.CallToolResult, any, error) {
		content := ticketContent{
			Title:       args.Title,
			Description: args.Description,
			Design:      args.Design,
			Acceptance:  args.Acceptance,
			Type:        args.Type,
			Priority:    args.Priority,
			Parent:      args.Parent,
			Tags:        args.Tags,
		}
		if r := content.refusal(); r != nil {
			return r, nil, nil
		}
		dst, r := resolveDestination(store, sourceFor(req, args.Source), args.Repo, args.Project)
		if r != nil {
			return r, nil, nil
		}
		t := content.ticket()
		if r := dst.qualify(t, store, args.Project, defaultProject); r != nil {
			return r, nil, nil
		}

		res, err := ticket.CreateDiscovery(dst.store, ticket.DiscoveryRequest{Ticket: t, FindingKey: args.FindingKey})
		if err != nil {
			r, _ := actionError("create discovery", dst.frame(err))
			return r, nil, nil
		}
		dst.settle(res.Ticket)

		j := toJSON(res.Ticket)
		j.UnregisteredWarning = dst.unregisteredWarning
		if !res.Replayed {
			content.warn(&j, res.Ticket)
		}
		r, err = jsonResult(actionResultJSON{Ticket: j, Receipt: res.Receipt, Replayed: res.Replayed})
		return r, nil, err
	})
}
