package cmd

import (
	"fmt"
	"os"
	"strings"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/spf13/cobra"
)

var projectCmd = &cobra.Command{
	Use:   "project",
	Short: "Manage registered projects",
}

var projectRenameCmd = &cobra.Command{
	Use:   "rename <old> <new>",
	Short: "Rename a registered project across the central store",
	Long: `Rename a registered project: its store directory <central_root>/tickets/<old>,
its key in the shared config and this machine's local config, its catalog
entry, and every qualified <old>/<id> reference in any ticket's deps, links,
parent, dep-cargo and implementation field. Bare IDs and prose (descriptions,
notes) are left as written, and every ticket keeps its bare ID. It is one write
under the store lock, so every reader sees either the old name or the new one,
and afterwards an <old>/<id> no longer resolves.

<new> has to follow the project name rule (` + project.NamePattern + `). The rename
refuses, changing nothing, when <new> breaks it, is already registered, already
has a store directory or catalog entry, or differs only in case from another
registered project; when <old> is not registered; and when the store cannot be
read whole. A rename that only changes case (NextBoard to nextboard) is allowed.
In a git store, a case-only rename commits the directory move itself, since
git on a case-insensitive filesystem cannot stage it; ` + "`tk sync`" + ` commits the rest
and pushes.

On another machine, run ` + "`tk sync`" + `, then the same ` + "`tk project rename <old> <new>`" + `.
That is the one case where a registered <new> is not refused: when the shared
store already carries the rename (<new> registered with a store directory,
<old> neither registered nor catalogued) and this machine's local config still
keys its entry by <old>, only that entry (path, verify_timeout,
verify_checkouts) moves to <new>, and the directory's spelling on disk is
corrected if a pull left the old one.

Prints every file it changed.`,
	Args: cobra.ExactArgs(2),
	RunE: runProjectRename,
}

func init() {
	projectCmd.AddCommand(projectRenameCmd)
	rootCmd.AddCommand(projectCmd)
}

func runProjectRename(cmd *cobra.Command, args []string) error {
	cmd.SilenceUsage = true
	root, err := project.CentralStoreRoot()
	if err != nil {
		return err
	}
	res, err := ticket.RenameProject(root, args[0], args[1])
	printProjectRename(res, err != nil)
	return err
}

// printProjectRename names everything the rename wrote, so a rename that
// failed part-way can be finished or undone by hand from its output.
func printProjectRename(res *ticket.ProjectRename, failed bool) {
	wrote := len(res.Rewritten) > 0 || res.Directory != "" || res.Catalog || len(res.Config) > 0 || res.Git != ""
	if failed {
		if wrote {
			fmt.Fprintf(os.Stderr, "Rename of %s to %s failed part-way; written before the failure:\n", res.Old, res.New)
		}
	} else if res.PickedUp {
		fmt.Printf("Picked up the rename of %s to %s made on another machine\n", res.Old, res.New)
	} else {
		fmt.Printf("Renamed project %s to %s\n", res.Old, res.New)
	}
	out := os.Stdout
	if failed {
		out = os.Stderr
	}
	if len(res.Rewritten) > 0 {
		fmt.Fprintf(out, "  references rewritten in %d ticket(s):\n", len(res.Rewritten))
		for _, r := range res.Rewritten {
			fmt.Fprintf(out, "    %s (%s)\n", r.ID, strings.Join(r.Fields, ", "))
		}
	}
	if res.Directory != "" {
		fmt.Fprintf(out, "  directory: %s\n", res.Directory)
	}
	if res.Catalog {
		fmt.Fprintf(out, "  catalog: namespace %s renamed to %s\n", res.Old, res.New)
	}
	for _, path := range res.Config {
		fmt.Fprintf(out, "  config: %s\n", path)
	}
	if res.Git != "" {
		fmt.Fprintf(out, "  git: directory move committed as %s; run `tk sync` to commit the rest and push\n", res.Git)
	}
	if !failed && !res.PickedUp {
		fmt.Printf("On each other machine: run `tk sync`, then `tk project rename %s %s`\n", res.Old, res.New)
	}
}
