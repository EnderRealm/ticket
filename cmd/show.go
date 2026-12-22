package cmd

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/spf13/cobra"
)

var showCmd = &cobra.Command{
	Use:     "show <id> [id...]",
	Aliases: []string{"get"},
	Short:   "Display ticket details",
	Long: `Display ticket details. An epic ends with a Progress section: its children
counted by status across every namespace and whether that count is complete
(the store read in full). A leaf whose parent does not make it a child ends
with a Relationship section saying why. Children and Blocking list tickets from
any namespace, qualified; a ticket the audit flags ends with a Findings section.

IDs match on prefix: 'tk show 5c4' matches 'nw-5c46'.`,
	Args: cobra.MinimumNArgs(1),
	RunE: runShow,
}

func init() {
	showCmd.Flags().Bool("metadata", false, "show only frontmatter fields and description")
	rootCmd.AddCommand(showCmd)
}

func runShow(cmd *cobra.Command, args []string) error {
	metadataOnly, _ := cmd.Flags().GetBool("metadata")
	var show func(id string) error
	if hosted != nil {
		ns, err := hostedScope()
		if err != nil {
			return err
		}
		show = func(id string) error { return showHosted(ns, id, metadataOnly) }
	} else {
		store := TicketStore()
		show = func(id string) error { return showTicket(store, id, metadataOnly) }
	}
	for i, id := range args {
		if i > 0 {
			fmt.Println()
		}
		if err := show(id); err != nil {
			return err
		}
	}
	return nil
}

// showView is what tk show prints about one ticket: the ticket under the ID it
// is shown as, and what the graph says around it.
type showView struct {
	t *ticket.Ticket
	// qid is the ticket's qualified ID, and resolve finds a reference the
	// ticket holds, read relative to its namespace.
	qid     string
	resolve func(ref string) (*ticket.Ticket, bool)
	// tickets is every ticket in every namespace, qualified, for the ones
	// that depend on this one.
	tickets  []*ticket.Ticket
	children []*ticket.Ticket
	progress ticket.EpicProgress
	// relationshipIssue is why a leaf's parent does not make it a child.
	relationshipIssue string
	findings          func() (ticket.Findings, error)
}

func showTicket(store *ticket.FileStore, id string, metadataOnly bool) error {
	t, err := store.Get(id)
	if err != nil {
		return err
	}

	if metadataOnly {
		return printMetadata(t)
	}

	// Relationships come off the graph: every reference is resolved relative
	// to the ticket holding it, by exact qualified ID, so a foreign parent gets
	// its title and a done foreign dep is not a blocker — and an ambiguous or
	// foreign reference the graph cannot answer stays unknown rather than
	// being guessed.
	snap, err := store.Snapshot()
	if err != nil {
		return err
	}
	ns := store.Project
	qid := ticket.FormatNamespacedID(ns, t.ID)
	// The header comes off the same reading as everything under it: the
	// snapshot's copy carries the derived status and the stamped relationship
	// issue, so a child written between Get and the snapshot cannot make the
	// status disagree with the counts. The ID stays the bare one a project
	// store prints.
	if cur, ok := snap.Get(qid); ok {
		view := *cur
		view.ID = t.ID
		t = &view
	}
	return printShow(showView{
		t:   t,
		qid: qid,
		resolve: func(ref string) (*ticket.Ticket, bool) {
			return snap.Get(ticket.QualifyRef(ns, ref))
		},
		tickets:           snap.Tickets,
		children:          snap.Children(qid),
		progress:          snap.Progress(qid),
		relationshipIssue: ticket.RelationshipIssue(t),
		// Off the snapshot the sections above were already read from, so it
		// adds no store read.
		findings: func() (ticket.Findings, error) { return ticket.AuditorOver(store, snap).Ticket(t) },
	})
}

// showHosted is showTicket in hosted mode: the ticket as ticket_show reports
// it, with its children, progress and findings, and the graph for the tickets
// around it.
func showHosted(ns, id string, metadataOnly bool) error {
	r, err := hosted.show(hostedRef(ns, id))
	if err != nil {
		return err
	}
	t := r.ticket(localID(r.ID))
	if metadataOnly {
		return printMetadata(t)
	}
	rows, err := hosted.graph()
	if err != nil {
		return err
	}
	byID := map[string]*ticket.Ticket{}
	var tickets []*ticket.Ticket
	for _, row := range rows {
		tk := row.ticket(row.ID)
		byID[row.ID] = tk
		tickets = append(tickets, tk)
	}
	var children []*ticket.Ticket
	for _, c := range r.Children {
		children = append(children, c.ticket(c.ID))
	}
	progress := r.Counts
	progress.Total, progress.Complete, progress.Diagnostics = r.ChildrenTotal, r.Complete, r.Diagnostics
	findings := ticket.Findings{}
	if r.Audit != nil {
		findings = *r.Audit
	}
	owner, _ := ticket.ParseNamespacedID(r.ID)
	return printShow(showView{
		t:   t,
		qid: r.ID,
		resolve: func(ref string) (*ticket.Ticket, bool) {
			tk, ok := byID[ticket.QualifyRef(owner, ref)]
			return tk, ok
		},
		tickets:           tickets,
		children:          children,
		progress:          progress,
		relationshipIssue: r.RelationshipIssue,
		findings:          func() (ticket.Findings, error) { return findings, nil },
	})
}

// printMetadata prints only the frontmatter, title and description: no notes
// and no relationships.
func printMetadata(t *ticket.Ticket) error {
	meta := *t
	meta.Notes = nil
	data, err := ticket.Serialize(&meta)
	if err != nil {
		return err
	}
	fmt.Print(sanitizeRenderedDocument(string(data)))
	return nil
}

func printShow(v showView) error {
	t, resolve, qid := v.t, v.resolve, v.qid

	// Serialize the base ticket content.
	data, err := ticket.Serialize(t)
	if err != nil {
		return err
	}

	// Render timestamps in local wall-clock time for human-facing output.
	output := localizeTimestamps(string(data), t)

	// Annotate parent line with title.
	if t.Parent != "" {
		if parent, ok := resolve(t.Parent); ok {
			output = strings.Replace(output,
				"parent: "+t.Parent,
				"parent: "+t.Parent+"  # "+parent.Title,
				1)
		}
	}

	// Annotate the claim line with whether it holds now.
	if c := ticket.ReportClaim(t, time.Now()); c != nil {
		state := "expired"
		if c.Live {
			state = "live"
		}
		line := ticket.ClaimField + ": " + t.Extra[ticket.ClaimField]
		output = strings.Replace(output, line, line+"  # "+state, 1)
	}

	fmt.Print(sanitizeRenderedDocument(output))

	// Outputs: what the ticket produced, for downstream handoff.
	if len(t.Outputs) > 0 {
		keys := make([]string, 0, len(t.Outputs))
		for k := range t.Outputs {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Print("\n## Outputs\n\n")
		for _, k := range keys {
			fmt.Printf("- %s: %s\n", ticket.SanitizeControl(k), ticket.SanitizeControl(t.Outputs[k]))
		}
	}

	// Dep cargo: what flows across each annotated dependency edge.
	if len(t.DepCargo) > 0 {
		keys := make([]string, 0, len(t.DepCargo))
		for k := range t.DepCargo {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Print("\n## Dep Cargo\n\n")
		for _, k := range keys {
			fmt.Printf("- %s: %s\n", ticket.SanitizeControl(k), ticket.SanitizeControl(t.DepCargo[k]))
		}
	}

	// Blockers: deps at neither done nor testing status, shown as the ticket
	// spells them.
	var blockers []string
	for _, depID := range t.Deps {
		dep, ok := resolve(depID)
		if !ok || (dep.Status != ticket.StatusDone && dep.Status != ticket.StatusTesting) {
			blockers = append(blockers, depID)
		}
	}
	if len(blockers) > 0 {
		fmt.Print("\n## Blockers\n\n")
		for _, id := range blockers {
			if dep, ok := resolve(id); ok {
				fmt.Printf("- %s [%s] %s\n", ticket.SanitizeControl(id), dep.Status, ticket.SanitizeControl(dep.Title))
			} else {
				fmt.Printf("- %s [unknown]\n", ticket.SanitizeControl(id))
			}
		}
	}

	// Blocking: tickets in any namespace that depend on this one and aren't
	// done or in testing. A testing ticket has landed and holds none of its
	// dependents, so it lists none. Each dep is read relative to the ticket
	// holding it, so a dep on this ID from another namespace counts and a
	// same-suffix dep on another project's ticket does not.
	var blocking []*ticket.Ticket
	for _, tk := range v.tickets {
		if tk.Status == ticket.StatusDone || tk.Status == ticket.StatusTesting {
			continue
		}
		tns, _ := ticket.ParseNamespacedID(tk.ID)
		for _, depID := range tk.Deps {
			if ticket.QualifyRef(tns, depID) == qid {
				blocking = append(blocking, tk)
				break
			}
		}
	}
	if len(blocking) > 0 && t.Status != ticket.StatusTesting {
		fmt.Print("\n## Blocking\n\n")
		for _, tk := range blocking {
			fmt.Printf("- %s [%s] %s\n", ticket.SanitizeControl(tk.ID), tk.Status, ticket.SanitizeControl(tk.Title))
		}
	}

	// Children: the tickets the graph places under this epic, from every
	// namespace, under their qualified IDs.
	if len(v.children) > 0 {
		fmt.Print("\n## Children\n\n")
		for _, tk := range v.children {
			fmt.Printf("- %s [%s] %s\n", ticket.SanitizeControl(tk.ID), tk.Status, ticket.SanitizeControl(tk.Title))
		}
	}

	// Links, shown as the ticket spells them.
	if len(t.Links) > 0 {
		fmt.Print("\n## Linked\n\n")
		for _, id := range t.Links {
			if tk, ok := resolve(id); ok {
				fmt.Printf("- %s [%s] %s\n", ticket.SanitizeControl(id), tk.Status, ticket.SanitizeControl(tk.Title))
			} else {
				fmt.Printf("- %s [unknown]\n", ticket.SanitizeControl(id))
			}
		}
	}

	// Progress: the counts the epic's status was derived from, off the same
	// snapshot, and whether that snapshot saw the whole store.
	if t.Type == ticket.TypeEpic {
		p := v.progress
		fmt.Print("\n## Progress\n\n")
		fmt.Printf("children: %d — done %d, closed %d, open %d, testing %d, ready %d, backlog %d\n", p.Total, p.Done, p.Closed, p.Open, p.Testing, p.Ready, p.Backlog)
		if p.Complete {
			fmt.Println("complete: yes")
		} else {
			fmt.Println("complete: no")
			for _, d := range p.Diagnostics {
				fmt.Printf("  %s\n", ticket.SanitizeControl(d))
			}
		}
	} else if issue := v.relationshipIssue; issue != "" {
		// Why this leaf is no epic's child and never automatically runnable.
		fmt.Print("\n## Relationship\n\n")
		fmt.Println(ticket.SanitizeControl(issue))
	}

	// Findings: what `tk audit` holds against this ticket. Shown on done and
	// closed tickets too — the status line already says the ticket is
	// finished, and the reader asked about this one.
	findings, err := v.findings()
	if err != nil {
		return err
	}
	if !findings.Empty() {
		fmt.Print("\n## Findings\n\n")
		printFindings(findings)
	}

	return nil
}

// printFindings lists one ticket's audit findings in the vocabulary `tk audit`
// prints them in, without the ID — the reader is looking at that ticket. The
// kinds and fields are ours and print bare; everything read off the store is
// sanitized, and the envelope tail is quoted the way the audit quotes it.
func printFindings(f ticket.Findings) {
	if v := f.Parent; v != nil {
		fmt.Printf("- %s  parent: %s  (%s)\n", v.Kind, ticket.SanitizeControl(v.Parent), ticket.SanitizeControl(v.Detail))
	}
	if d := f.EpicStatus; d != nil {
		fmt.Printf("- %s  stored: %s  reads: %s\n", d.Kind, storedStatus(d.Stored), d.Derived)
	}
	for _, c := range f.Content {
		switch c.Kind {
		case ticket.ContentEnvelopeFragment:
			fmt.Printf("- %s  %s: %q\n", c.Kind, c.Field, c.Detail)
		case ticket.ContentTwoMarkers:
			fmt.Printf("- %s  %d criterion(s)\n", c.Kind, c.Criteria)
		case ticket.ContentLegacyReviewLog:
			fmt.Printf("- %s  %d bytes\n", c.Kind, c.Bytes)
		default:
			fmt.Printf("- %s\n", c.Kind)
		}
	}
}

// sanitizeRenderedDocument covers the whole stored document, not only titles:
// body text is equally untrusted. It preserves renderer-owned line breaks and
// leaves the Ticket untouched so JSON paths still carry the stored bytes.
func sanitizeRenderedDocument(rendered string) string {
	lines := strings.Split(rendered, "\n")
	for i := range lines {
		lines[i] = ticket.SanitizeControl(lines[i])
	}
	return strings.Join(lines, "\n")
}

// localizeTimestamps rewrites the created/updated/completed frontmatter values
// in serialized ticket output from UTC (as written by Serialize) to local
// wall-clock time with no zone offset, for human-facing CLI display. The
// on-disk file is unaffected.
func localizeTimestamps(serialized string, t *ticket.Ticket) string {
	const localLayout = "2006-01-02T15:04:05"
	fields := []struct {
		key string
		ts  time.Time
	}{
		{"created", t.Created},
		{"updated", t.Updated},
		{"completed", t.Completed},
	}
	for _, f := range fields {
		if f.ts.IsZero() {
			continue
		}
		serialized = strings.Replace(serialized,
			f.key+": "+f.ts.UTC().Format(time.RFC3339),
			f.key+": "+f.ts.Local().Format(localLayout),
			1)
	}
	return serialized
}
