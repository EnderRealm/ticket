package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sort"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/journal"
	"github.com/spf13/cobra"
)

var recomputeProject string

var recomputeCmd = &cobra.Command{
	Use:   "recompute",
	Short: "Rebuild commit journal from git history",
	Long: "Delete and rebuild commits.jsonl by scanning the full git history for bracket-ref commits.\n\n" +
		"The history is the one the journal watch lands from: the checked-out branch's upstream,\n" +
		"as last fetched, in a checkout with a remote, and HEAD in one without. Recompute does not\n" +
		"fetch: commits pushed since the last fetch are left for the watch cycle to journal and land.\n" +
		"A checkout whose branch has no upstream on a remote has none, and the old journal is kept.",
	RunE: runRecompute,
}

func init() {
	recomputeCmd.Flags().StringVar(&recomputeProject, "project", "", "project name (default: resolve from CWD)")
	rootCmd.AddCommand(recomputeCmd)
}

func runRecompute(cmd *cobra.Command, args []string) error {
	if err := refuseIsolatedStore("recompute"); err != nil {
		return err
	}

	cfg, err := project.Load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	name := recomputeProject
	if name == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return err
		}
		name, _ = project.ResolveName(cfg, cwd, "")
	}
	if name == "" {
		return fmt.Errorf("cannot determine project — use --project or run from a registered project directory")
	}

	entry, ok := cfg.Projects[name]
	if !ok {
		return fmt.Errorf("project %q not found in config", name)
	}
	if entry.Path == "" {
		return fmt.Errorf("project %q has no path configured", name)
	}

	jPath, err := journal.JournalPath(name)
	if err != nil {
		return err
	}

	// Scan the full history the watch cycle lands from, which it then extends:
	// a commit recorded here is one the cycle skips, so an unpushed one would
	// never land, and nor would a pushed one this scan fetched first — only the
	// cycle fetches. Scanned before the old journal goes, so a checkout with no
	// pushed history to scan keeps it.
	commits, warning, ok, err := journal.LandedCommits(context.Background(), entry.Path, "", entry.RegisteredAt, false)
	if !ok {
		return fmt.Errorf("%s", warning)
	}
	if err != nil {
		return err
	}
	if warning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	}

	// Delete existing journal
	if err := os.Remove(jPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove old journal: %w", err)
	}

	var entries []journal.Entry
	for _, commit := range commits {
		actions := journal.ExtractTicketActions(commit.Msg)
		if len(actions) == 0 {
			continue
		}

		files, added, removed, branch, _ := journal.GetDiffStats(entry.Path, commit.SHA)

		// Same resolution the watch cycle applies, since this rebuilds the file
		// the watch cycle appends to: a ref keyed by its namespaced form here
		// would split one ticket's history across two keys and hide the
		// recomputed half from every reader that queries by bare ID.
		resolved := journal.ResolveActions(name, actions)

		tickets := make([]string, 0, len(resolved))
		for ticketID := range resolved {
			tickets = append(tickets, ticketID)
		}
		sort.Strings(tickets)

		for _, ticketID := range tickets {
			entries = append(entries, journal.Entry{
				SHA:          commit.SHA,
				Ticket:       ticketID,
				Repo:         entry.Path,
				TS:           commit.TS,
				Msg:          commit.Msg,
				Author:       commit.Author,
				Action:       resolved[ticketID],
				FilesChanged: files,
				LinesAdded:   added,
				LinesRemoved: removed,
				Branch:       branch,
			})
		}
	}

	if err := journal.AppendEntries(name, entries); err != nil {
		return err
	}

	if jsonOutput {
		data, _ := json.MarshalIndent(map[string]any{
			"project": name,
			"commits": len(commits),
			"entries": len(entries),
			"journal": jPath,
		}, "", "  ")
		fmt.Println(string(data))
		return nil
	}

	fmt.Printf("recomputed %s: %d commits → %d journal entries\n", name, len(commits), len(entries))
	return nil
}
