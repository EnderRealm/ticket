package cmd

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/spf13/cobra"
)

var initCmd = &cobra.Command{
	Use:   "init",
	Short: "Initialize ticket storage for this project",
	Long: `Initialize tk and register this repo as a project, setting up the central
store first if it is not configured. A .tickets/ directory in the repo is
imported through the validating store boundary.

A project name is registered only if it is lowercase letters, digits and
hyphens, starting with a letter or digit (^[a-z0-9][a-z0-9-]*$). A name
derived from the git remote or the directory is lowercased when that alone
makes it valid, saying so on stderr; otherwise, and for a --project that breaks
the rule, init refuses and writes nothing. A name the central store already
registers is joined as it stands, even outside the rule, and a name differing
only in case from a registered one is refused; tk audit reports names outside
the rule for renaming.

In a store whose catalog.yaml requires a feature (one tk activate has run on),
init also catalogues the project as kind project, unless the catalog already
lists it, and writes its tickets/<project>/.namespace marker, so the store stays
activated. A store with no catalog is left for tk activate to catalogue.

Hosted mode: a machine whose ~/.ticket/config.yaml names a server (a tk
server's https URL, or http to a loopback address) reads and writes tickets
through it, with the bearer token in server_token_file (default
~/.ticket/server-token, mode 0600). There init maps this checkout to a project
the server registers, in the local config only; it creates nothing on the
server and takes no --central-root. status, query, show, ls, frontier,
criteria, verify, land, pass, fail, retest, create, edit, add-note, dep, attach,
claim and release run against the server; every other command is refused, and a
local central_root is never read. Commands run by verify still run here, in this
machine's checkout under its verify_allow and verify_timeout, and the result is
recorded on the server. TK_STORE_ROOT keeps a run local and off the server.`,
	RunE: runInit,
}

func init() {
	f := initCmd.Flags()
	f.String("project", "", "project name (default: auto-detect)")
	f.Bool("yes", false, "non-interactive mode")
	f.String("central-root", "", "path to central ticket store root")

	rootCmd.AddCommand(initCmd)
}

func runInit(cmd *cobra.Command, args []string) error {
	projectFlag, _ := cmd.Flags().GetString("project")
	centralRootFlag, _ := cmd.Flags().GetString("central-root")
	yes, _ := cmd.Flags().GetBool("yes")

	if hosted != nil {
		if centralRootFlag != "" {
			return fmt.Errorf("--central-root does not apply in hosted mode: this machine's tickets are on %s", hosted.server)
		}
		return runInitHosted(projectFlag)
	}

	cfg, err := project.Load()
	if err != nil {
		return err
	}

	// If central store isn't configured, choose one now. It is saved only once
	// the name has passed, so a refused name leaves no trace.
	centralRoot, rootErr := project.CentralStoreRoot()
	firstTime := rootErr != nil
	if firstTime {
		// Not configured yet — need a central root path.
		if centralRootFlag != "" {
			centralRoot = centralRootFlag
		} else if yes {
			return fmt.Errorf("central store not configured: use --central-root to specify path")
		} else {
			fmt.Print("Central ticket store path: ")
			scanner := bufio.NewScanner(os.Stdin)
			if scanner.Scan() {
				centralRoot = strings.TrimSpace(scanner.Text())
			}
			if centralRoot == "" {
				return fmt.Errorf("central store path is required")
			}
		}

		// Expand ~ if present.
		if strings.HasPrefix(centralRoot, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return err
			}
			centralRoot = filepath.Join(home, centralRoot[2:])
		}

		abs, err := filepath.Abs(centralRoot)
		if err != nil {
			return err
		}
		centralRoot = abs

		// The registrations the name is checked against, and the ones the save
		// below must carry over, are in that root's shared config, which Load
		// cannot reach until the root is saved.
		cfg, err = project.LoadFor(centralRoot)
		if err != nil {
			return err
		}
	}

	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	repoPath := project.DetectProjectPath(cwd)
	localTicketsDir := filepath.Join(repoPath, ".tickets")
	hasLocalTickets := dirExists(localTicketsDir)

	copyLocalToCentral := hasLocalTickets

	projectName, source := project.ResolveName(cfg, repoPath, projectFlag)
	if projectName == "" {
		return fmt.Errorf("failed to resolve project name")
	}
	// Before the central directory is made: registering would bind a checkout
	// to the one namespace that has none, and the directory it creates would
	// then collide with the catalogued Root at activation.
	if project.IsRoot(projectName) {
		return project.ErrRootBinding
	}
	// A name the central store already registers is joined as it stands, as it
	// was before the rule: lowercasing it would register a second namespace on
	// the same directory of a case-insensitive filesystem. An explicit --project
	// is held to the rule regardless, and so is a config entry matched by path
	// that is not registered, since init registering it is new.
	//
	// renamedFrom is that unregistered entry's key when it is lowercased: the
	// registration replaces the entry rather than standing beside it, because two
	// entries on one path leave which of them the checkout resolves to up to
	// map order.
	renamedFrom := ""
	if source == project.SourceFlag || !project.CentralRegistered(cfg, projectName) {
		if !project.RegistrableName(projectName) {
			if source == project.SourceFlag {
				return fmt.Errorf("--project %q cannot be registered: %s", projectName, project.NameRule)
			}
			lowered := strings.ToLower(projectName)
			if !project.RegistrableName(lowered) {
				return fmt.Errorf("project name %q (from %s) cannot be registered, even lowercased: %s — pass --project with a name that follows it", projectName, source, project.NameRule)
			}
			fmt.Fprintf(os.Stderr, "tk: project name %q (from %s) lowercased to %q: %s\n", projectName, source, lowered, project.NameRule)
			if source == project.SourceConfig {
				renamedFrom = projectName
			}
			projectName = lowered
		}
		if name := project.RegisteredCaseTwin(cfg, projectName); name != "" {
			return fmt.Errorf("project name %q differs only in case from the registered project %q, so the two would share one store directory: rename %q with `tk project rename`, then run `tk init` again", projectName, name, name)
		}
	}

	if firstTime {
		// Persist the central root into config.
		if err := project.Save(cfg); err != nil {
			return err
		}
		// Reload config after saving central root.
		cfg, err = project.Load()
		if err != nil {
			return err
		}
	}

	registeredAt := time.Now().UTC().Format(time.RFC3339)
	// A re-run must not undo a setting nobody re-stated: UpsertProject replaces
	// the whole entry, so every per-project setting init does not own is carried
	// over from the existing entry. verify_timeout and verify_checkouts are set by
	// hand and never by init; dropping them would silently restore the 120s bound
	// the project moved away from and refuse the checkouts it named. auto_link
	// and auto_close default on only for a new registration — resetting them
	// would undo a journaling opt-out, and `tk init` is the documented migration for a registered repo.
	// An entry without `store: central` (local-only, or a legacy `store: local`)
	// is unregistered, so init registering it is new and its false flags are not
	// a choice to keep.
	verifyTimeout := ""
	var verifyCheckouts []string
	autoLink := true
	autoClose := true
	existing, ok := cfg.Projects[projectName]
	if !ok && renamedFrom != "" {
		existing, ok = cfg.Projects[renamedFrom]
	}
	if ok {
		if existing.RegisteredAt != "" {
			registeredAt = existing.RegisteredAt
		}
		verifyTimeout = existing.VerifyTimeout
		verifyCheckouts = existing.VerifyCheckouts
		if project.CentralRegistered(cfg, projectName) {
			autoLink = existing.AutoLink
			autoClose = existing.AutoClose
		}
	}

	centralDir, err := project.CentralProjectDir(projectName)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(centralDir, 0o755); err != nil {
		return err
	}
	var imported, skipped []string
	if copyLocalToCentral {
		imported, skipped, err = importTicketFiles(localTicketsDir, ticket.NewProjectFileStore(centralDir, projectName))
		if err != nil {
			return err
		}
	}
	// A throwaway store keeps no history, and bootstrapping git in one is not
	// merely useless: an override root nested inside another repo would stage
	// and commit the sandbox's own files into that repo, which the override's
	// "nothing is committed or pushed" contract forbids.
	//
	// `init` is gate-exempt, so the pre-run check that refuses a set-but-unusable
	// override never ran for it — but project.Load above resolves through the
	// same override and has already failed on one, so the error return here is
	// defence in depth rather than where that refusal lives.
	_, isolated, err := project.StoreRootOverride()
	if err != nil {
		return err
	}
	if !isolated {
		if err := bootstrapCentralStoreGit(centralRoot); err != nil {
			return err
		}
	}

	if renamedFrom != "" {
		delete(cfg.Projects, renamedFrom)
	}
	// Journaling on by registration: the `[ticket-id]` commit discipline exists
	// for the watcher, and the commit journal is the only commit→ticket trail
	// there is. Registering with both flags off made every store's journal inert
	// — a default hardcoded here rather than one anybody chose. The flags stay
	// explicit in the shared config, so turning either back off is an edit, and
	// a re-run keeps whatever that edit chose.
	cfg.UpsertProject(projectName, project.ProjectConfig{
		Path:            repoPath,
		VerifyTimeout:   verifyTimeout,
		VerifyCheckouts: verifyCheckouts,
		Store:           "central",
		AutoLink:        autoLink,
		AutoClose:       autoClose,
		RegisteredAt:    registeredAt,
	})
	if err := project.Save(cfg); err != nil {
		return err
	}
	// After the registration is saved, so a refusal here leaves a registered
	// project that a re-run of init catalogues.
	if err := ticket.CatalogueRegistered(centralRoot, projectName); err != nil {
		return fmt.Errorf("project %q is registered but not catalogued: %w — repair it and run `tk init` again", projectName, err)
	}

	fmt.Println()
	fmt.Println("── Setup complete ──")
	fmt.Println()
	fmt.Printf("  project:  %s\n", projectName)
	fmt.Printf("  store:    central (%s)\n", centralDir)
	if copyLocalToCentral {
		fmt.Printf("  imported: %d ticket(s) from .tickets/\n", len(imported))
		fmt.Printf("  skipped:  %d already in the central store\n", len(skipped))
		fmt.Println("            original .tickets/ kept as backup")
	}
	fmt.Println()

	return nil
}

// runInitHosted maps this checkout to a project the server registers, in the
// local config alone: on a hosted machine init records where the project's
// code is, which only this machine knows, and creates nothing on the server.
func runInitHosted(explicit string) error {
	cfg, err := project.Load()
	if err != nil {
		return err
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	repoPath := project.DetectProjectPath(cwd)
	name, source := project.ResolveName(cfg, repoPath, explicit)
	if name == "" {
		return fmt.Errorf("failed to resolve project name")
	}
	if project.IsRoot(name) {
		return project.ErrRootBinding
	}
	var store struct {
		Projects     map[string]string `json:"projects"`
		Unregistered []string          `json:"unregistered"`
	}
	if err := hosted.call("ticket_store_info", nil, &store); err != nil {
		return err
	}
	if _, ok := store.Projects[name]; !ok || slices.Contains(store.Unregistered, name) {
		return fmt.Errorf("project %q (from %s) is not registered on %s: register it on the server's host, or pass --project with a project it registers", name, source, hosted.server)
	}
	p := cfg.Projects[name]
	p.Path, p.Store = repoPath, "central"
	cfg.UpsertProject(name, p)
	if err := project.Save(cfg); err != nil {
		return err
	}

	fmt.Println()
	fmt.Println("── Setup complete ──")
	fmt.Println()
	fmt.Printf("  project:  %s\n", name)
	fmt.Printf("  store:    hosted (%s)\n", hosted.server)
	fmt.Printf("  path:     %s\n", repoPath)
	fmt.Println()
	return nil
}

func bootstrapCentralStoreGit(storeRoot string) error {
	if err := os.MkdirAll(storeRoot, 0o755); err != nil {
		return err
	}

	// Check if storeRoot is already inside a git repo (e.g., a subdirectory
	// of another repo). If so, skip git init — the parent repo owns history.
	alreadyInRepo := false
	if _, err := exec.Command("git", "-C", storeRoot, "rev-parse", "--is-inside-work-tree").Output(); err == nil {
		alreadyInRepo = true
	}

	if !alreadyInRepo && !dirExists(filepath.Join(storeRoot, ".git")) {
		if out, err := exec.Command("git", "-C", storeRoot, "init").CombinedOutput(); err != nil {
			return fmt.Errorf("central store git init failed: %v (%s)", err, strings.TrimSpace(string(out)))
		}
	}

	// Set local identity if not already configured (only for standalone repos)
	if !alreadyInRepo {
		email, _ := execCommand("git", "-C", storeRoot, "config", "--get", "user.email")
		if email == "" {
			cfgEmail := "tk@local"
			cfgName := "tk"
			if cfg, err := project.Load(); err == nil {
				if cfg.GitEmail != "" {
					cfgEmail = cfg.GitEmail
				}
				if cfg.GitName != "" {
					cfgName = cfg.GitName
				}
			}
			exec.Command("git", "-C", storeRoot, "config", "user.email", cfgEmail).Run()
			exec.Command("git", "-C", storeRoot, "config", "user.name", cfgName).Run()
		}
	}

	// Stage the store's own contents, and scope the staged-changes check and the
	// commit to the same paths. `-C` sets the working directory but not the
	// pathspec, so a pathspec-less add, diff or commit reaches the whole index of
	// the enclosing repo when the store root is nested inside one: the store's
	// init commit would carry whatever that repo's owner had staged, and could
	// consist of nothing else.
	var changed []string
	for _, path := range centralStorePaths {
		// config.yaml is normally written before the bootstrap runs, but a
		// central root whose config.yaml was deleted reaches here without one,
		// and `git add` on a pathspec that matches nothing is a hard error.
		// Only absence is skippable — a stat that fails any other way would
		// otherwise drop the path from the commit silently.
		if _, err := os.Stat(filepath.Join(storeRoot, path)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("central store stat %s failed: %w", path, err)
		}
		if out, err := exec.Command("git", "-C", storeRoot, "add", "--", path).CombinedOutput(); err != nil {
			return fmt.Errorf("central store git add %s failed: %v (%s)", path, err, strings.TrimSpace(string(out)))
		}
		// Commit only the paths that actually have staged changes: `git commit`
		// errors on a pathspec it knows nothing about, and an empty tickets/
		// directory stages nothing. Unlike add, a diff pathspec matching nothing
		// is not an error — it simply reports no changes.
		diff := exec.Command("git", "-C", storeRoot, "diff", "--cached", "--quiet", "--", path)
		if err := diff.Run(); err != nil {
			changed = append(changed, path)
		}
	}
	if len(changed) == 0 {
		return nil
	}

	commitArgs := append([]string{"-C", storeRoot, "commit", "-m", "tk: init central store", "--"}, changed...)
	if out, err := exec.Command("git", commitArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("central store git commit failed: %v (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// importTicketFiles reads the tickets in a repository's legacy .tickets/
// directory and writes them into the project's central store through
// ImportAll: one validated write, so a child resolves against the epic beside
// it in the batch, a batch the graph refuses leaves the store as it was, and
// a catalog requiring a feature this binary lacks refuses the migration the
// way it refuses every other write. A file that does not parse names itself
// and stops the migration before anything is written; the originals are left
// in place either way. Returns the bare IDs written and the ones the store
// already held, which is what keeps a re-run harmless.
func importTicketFiles(src string, store *ticket.FileStore) (imported, skipped []string, err error) {
	entries, err := os.ReadDir(src)
	if err != nil {
		return nil, nil, err
	}

	var batch []*ticket.Ticket
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".md") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(src, entry.Name()))
		if err != nil {
			return nil, nil, err
		}
		t, err := ticket.Parse(bytes.NewReader(raw))
		if err != nil {
			return nil, nil, fmt.Errorf("migrate .tickets: %s: %w", entry.Name(), err)
		}
		if t.ID == "" {
			return nil, nil, fmt.Errorf("migrate .tickets: %s: ticket ID is required", entry.Name())
		}
		batch = append(batch, t)
	}

	imported, skipped, err = store.ImportAll(batch)
	if err != nil {
		return nil, nil, fmt.Errorf("migrate .tickets: %w", err)
	}
	return imported, skipped, nil
}

func dirExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
