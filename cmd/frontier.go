package cmd

import (
	"encoding/json"
	"fmt"
	"path/filepath"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/spf13/cobra"
)

var frontierCmd = &cobra.Command{
	Use:   "frontier",
	Short: "List ready tickets whose dependencies are all testing, done or closed",
	Long: `List ready tickets whose dependencies are all testing, done or closed -- the
parallel-safe set to start next. A ticket in testing has landed, so it holds
none of its dependents, and is not itself listed. A generic ticket
(--workflow-kind generic: work a person does, or an event to observe) is left
out, since no run can start it; a ticket depending on one stays out until it is
testing, done or closed. The frontier is computed over the whole store:
--parent keeps the members of that epic (qualified project/id, or bare with
--project) and --project keeps one namespace's rows, and neither changes what
is ready.`,
	Args: cobra.NoArgs,
	RunE: runFrontier,
}

func init() {
	frontierCmd.Flags().String("parent", "", "only the children of this epic (qualified project/id, or bare with --project)")
	rootCmd.AddCommand(frontierCmd)
}

// runFrontier computes the frontier over the whole store and narrows it
// afterwards: --parent keeps the members the graph places under the epic, in
// every namespace, and --project (the persistent selector) keeps one
// namespace's rows. Neither changes what is ready — a project filter narrows
// the output, never the lookup.
func runFrontier(cmd *cobra.Command, args []string) error {
	frontier := localFrontier
	if hosted != nil {
		frontier = hostedFrontier
	}
	tickets, err := frontier(cmd)
	if err != nil {
		return err
	}

	if len(tickets) == 0 {
		printEmptyMessage()
		return nil
	}

	ticket.SortByPriorityID(tickets)

	if jsonOutput {
		items := make([]ticketJSON, 0, len(tickets))
		for _, t := range tickets {
			items = append(items, toTicketJSON(t))
		}
		data, err := json.MarshalIndent(items, "", "  ")
		if err != nil {
			return err
		}
		fmt.Println(string(data))
		return nil
	}

	// STATUS is ready and KIND coding for every row by construction — drop
	// both columns.
	newTableWriter("STATUS", "KIND").Print(tickets)
	return nil
}

// localFrontier is the frontier off the central store on this machine.
func localFrontier(cmd *cobra.Command) ([]*ticket.Ticket, error) {
	root, err := project.CentralStoreRoot()
	if err != nil {
		return nil, fmt.Errorf("frontier requires a configured central store: %w", err)
	}
	store := ticket.NewMultiStore(filepath.Join(root, "tickets"))
	if projectFlag != "" {
		if _, err := ticket.ResolveStoreForNamespace(projectFlag); err != nil {
			return nil, err
		}
	}

	// One reading: the frontier and the membership under --parent come off
	// the same snapshot.
	snap, err := store.Snapshot()
	if err != nil {
		return nil, err
	}
	tickets := ticket.FrontierOf(store, store.ListFromSnapshot(snap))

	if v, _ := cmd.Flags().GetString("parent"); v != "" {
		if p, _ := ticket.ParseNamespacedID(v); p == "" && projectFlag == "" {
			return nil, fmt.Errorf("--parent %q must be qualified (project/id), or pass --project to say which namespace it names", v)
		}
		parentID, err := snap.Resolve(projectFlag, v)
		if err != nil {
			return nil, err
		}
		if p, ok := snap.Get(parentID); ok && p.Type != ticket.TypeEpic {
			return nil, fmt.Errorf("--parent %s is type %s, not an epic", parentID, p.Type)
		}
		member := map[string]bool{}
		for _, c := range snap.Children(parentID) {
			member[c.ID] = true
		}
		var kept []*ticket.Ticket
		for _, t := range tickets {
			if member[t.ID] {
				kept = append(kept, t)
			}
		}
		tickets = kept
	}

	if projectFlag != "" {
		var filtered []*ticket.Ticket
		for _, t := range tickets {
			if p, _ := ticket.ParseNamespacedID(t.ID); p == projectFlag {
				filtered = append(filtered, t)
			}
		}
		tickets = filtered
	}

	return tickets, nil
}

// hostedFrontier is the server's frontier, computed over its whole store and
// narrowed the same way. A frontier row is metadata only, so --json reads each
// ticket in full for the fields a local row carries.
func hostedFrontier(cmd *cobra.Command) ([]*ticket.Ticket, error) {
	args := map[string]any{"all_projects": true}
	if projectFlag != "" {
		if _, err := hostedScope(); err != nil {
			return nil, err
		}
		args = map[string]any{"project": projectFlag}
	}
	if v, _ := cmd.Flags().GetString("parent"); v != "" {
		if p, _ := ticket.ParseNamespacedID(v); p == "" && projectFlag == "" {
			return nil, fmt.Errorf("--parent %q must be qualified (project/id), or pass --project to say which namespace it names", v)
		}
		args["parent"] = v
	}
	var res struct {
		Tickets []remoteTicket `json:"tickets"`
	}
	if err := hosted.call("ticket_frontier", args, &res); err != nil {
		return nil, err
	}
	var tickets []*ticket.Ticket
	for _, row := range res.Tickets {
		if jsonOutput {
			full, err := hosted.show(row.ID)
			if err != nil {
				return nil, err
			}
			row = full
		}
		tickets = append(tickets, row.ticket(row.ID))
	}
	return tickets, nil
}
