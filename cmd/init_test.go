package cmd

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// TestMain points the user cache directory at a temp tree, so the per-ticket
// lock files a write takes (see ticket.FileStore.lockFile) land there and go
// away with it rather than accumulating in the developer's real cache
// directory. It covers the tests that do not call setupTestHome as well. Both
// variables: os.UserCacheDir reads HOME on darwin and prefers XDG_CACHE_HOME
// elsewhere.
//
// It also turns off git auto-maintenance: every commit, and every push into a
// bare remote, spawns a detached `git maintenance run --auto`, which can outlive
// the test and still be writing into a fixture repo while t.TempDir removes it
// (see logGitTeardown). GIT_CONFIG_GLOBAL carries the setting because git keeps
// it for the receive-pack a local push runs in the bare remote, where it unsets
// GIT_CONFIG_COUNT. It replaces the global git config for every cmd test,
// including those that move HOME with setupTestHome, so a fixture that needs a
// setting configures it in its own repo.
//
// GIT_CONFIG_SYSTEM drops the machine's system config the same way, which
// receive-pack keeps too. Between them no fixture git, and no git the code
// under test runs, sees a developer's `commit.gpgsign`, `push.autoSetupRemote`,
// `pull.rebase` or `core.hooksPath`, any of which changes the push, pull and
// rebase outcomes the sync tests assert.
func TestMain(m *testing.M) {
	// Run through a symlink named tk, this binary is tk; see cutoverStudio.command.
	if filepath.Base(os.Args[0]) == "tk" {
		Execute()
		os.Exit(0)
	}
	dir, err := os.MkdirTemp("", "tk-test-cache")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", dir)
	os.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	gitConfig := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(gitConfig, []byte("[maintenance]\n\tauto = false\n"), 0o644); err != nil {
		panic(err)
	}
	os.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func setupTestHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	return home
}

func TestInitBootstrapGit(t *testing.T) {
	home := setupTestHome(t)

	// Create a fake project directory with git
	projDir := filepath.Join(home, "myproject")
	os.MkdirAll(projDir, 0o755)
	runGit(t, projDir, "init")
	runGit(t, projDir, "config", "user.email", "test@test.com")
	runGit(t, projDir, "config", "user.name", "test")

	centralRoot := filepath.Join(home, ".tickets")

	// Simulate what init does for central store
	centralDir := filepath.Join(centralRoot, "tickets", "myproject")
	os.MkdirAll(centralDir, 0o755)

	err := bootstrapCentralStoreGit(centralRoot)
	if err != nil {
		t.Fatalf("bootstrapCentralStoreGit: %v", err)
	}

	// Verify .git exists
	if !dirExists(filepath.Join(centralRoot, ".git")) {
		t.Error("expected .git directory in central store")
	}

	// Verify git identity was set
	email, _ := execCommand("git", "-C", centralRoot, "config", "--get", "user.email")
	if email != "tk@local" {
		t.Errorf("git email = %q, want tk@local", email)
	}
}

func TestInitImportsLocalTickets(t *testing.T) {
	home := setupTestHome(t)

	src := filepath.Join(home, "project", ".tickets")
	os.MkdirAll(src, 0o755)
	os.WriteFile(filepath.Join(src, "ticket-1234.md"), ticketFile("ticket-1234", "Test", ""), 0o644)
	os.WriteFile(filepath.Join(src, "other-5678.md"), ticketFile("other-5678", "Other", ""), 0o644)
	os.WriteFile(filepath.Join(src, "notamd.txt"), []byte("ignored"), 0o644)

	store := ticket.NewProjectFileStore(filepath.Join(home, ".tickets", "tickets", "project"), "project")
	imported, skipped, err := importTicketFiles(src, store)
	if err != nil {
		t.Fatalf("importTicketFiles: %v", err)
	}
	if len(imported) != 2 || len(skipped) != 0 {
		t.Errorf("imported %v, skipped %v; want two imported and none skipped", imported, skipped)
	}

	// The tickets land through the store, readable back as what the files
	// said; the non-.md file was never a ticket.
	for id, title := range map[string]string{"ticket-1234": "Test", "other-5678": "Other"} {
		got, err := store.Get(id)
		if err != nil {
			t.Fatalf("Get %s after import: %v", id, err)
		}
		if got.Title != title {
			t.Errorf("%s title = %q, want %q", id, got.Title, title)
		}
	}
	if _, err := os.Stat(filepath.Join(store.Dir, "notamd.txt")); !os.IsNotExist(err) {
		t.Error("non-.md file should not be imported")
	}

	// Verify originals are preserved
	if _, err := os.Stat(filepath.Join(src, "ticket-1234.md")); err != nil {
		t.Error("original file should be preserved")
	}

	// A re-run skips what the store already holds rather than overwriting it.
	imported, skipped, err = importTicketFiles(src, store)
	if err != nil {
		t.Fatalf("importTicketFiles again: %v", err)
	}
	if len(imported) != 0 || len(skipped) != 2 {
		t.Errorf("re-run imported %v, skipped %v; want none imported and two skipped", imported, skipped)
	}
}

// initWithLocalTickets registers a project whose repository holds a .tickets/
// directory with the given files, running `tk init --yes` from inside it, and
// returns the project's central directory and the error.
func initWithLocalTickets(t *testing.T, name string, files map[string][]byte) (string, error) {
	t.Helper()
	home := setupTestHome(t)

	centralRoot := filepath.Join(home, "central")
	os.MkdirAll(centralRoot, 0o755)
	project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}})

	projDir := filepath.Join(home, name)
	os.MkdirAll(filepath.Join(projDir, ".tickets"), 0o755)
	runGit(t, projDir, "init")
	runGit(t, projDir, "config", "user.email", "test@test.com")
	runGit(t, projDir, "config", "user.name", "test")
	for file, content := range files {
		os.WriteFile(filepath.Join(projDir, ".tickets", file), content, 0o644)
	}

	oldDir, _ := os.Getwd()
	os.Chdir(projDir)
	t.Cleanup(func() { os.Chdir(oldDir) })

	initCmd.Flags().Set("yes", "true")
	initCmd.Flags().Set("project", name)
	t.Cleanup(func() {
		initCmd.Flags().Set("yes", "false")
		initCmd.Flags().Set("project", "")
	})

	return filepath.Join(centralRoot, "tickets", name), runInit(initCmd, nil)
}

// An epic and its child migrate together: the batch is validated as a whole,
// so the child's bare parent resolves against the epic beside it rather than
// against a store that does not hold it yet.
func TestInitImportsAnEpicWithItsChild(t *testing.T) {
	centralDir, err := initWithLocalTickets(t, "epicproject", map[string][]byte{
		"epic-1111.md":  []byte("---\nid: epic-1111\nstatus: backlog\ntype: epic\npriority: 2\n---\n\n# Epic\n"),
		"child-2222.md": ticketFile("child-2222", "Child", "epic-1111"),
	})
	if err != nil {
		t.Fatalf("runInit with .tickets: %v", err)
	}

	store := ticket.NewProjectFileStore(centralDir, "epicproject")
	child, err := store.Get("child-2222")
	if err != nil {
		t.Fatalf("Get child after import: %v", err)
	}
	if issue := ticket.RelationshipIssue(child); issue != "" {
		t.Errorf("child's parent did not resolve: %s", issue)
	}
	snap, err := store.Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	children := snap.Children("epicproject/epic-1111")
	if len(children) != 1 || children[0].ID != "epicproject/child-2222" {
		t.Errorf("epic's children = %v, want the imported child", children)
	}
}

// A legacy file is parsed and written back through the store, and a quoted
// extra holding a newline and `parent: ...` is one value to the parser: the
// migrated ticket must carry that value and no parent, not a parent the
// boundary never validated because the value was written back plain.
func TestInitImportPreservesAQuotedExtraWithoutAcquiringAParent(t *testing.T) {
	centralDir, err := initWithLocalTickets(t, "quoteproject", map[string][]byte{
		"leaf-1111.md": ticketFile("leaf-1111", "Leaf", ""),
		"memo-2222.md": []byte("---\nid: memo-2222\nstatus: ready\ntype: feature\npriority: 2\nmemo: \"text\\nparent: quoteproject/leaf-1111\"\n---\n\n# Memo\n"),
	})
	if err != nil {
		t.Fatalf("runInit with .tickets: %v", err)
	}

	store := ticket.NewProjectFileStore(centralDir, "quoteproject")
	memo, err := store.Get("memo-2222")
	if err != nil {
		t.Fatalf("Get memo after import: %v", err)
	}
	if memo.Parent != "" {
		t.Errorf("imported ticket acquired parent %q from a quoted extra", memo.Parent)
	}
	if memo.Extra["memo"] != "text\nparent: quoteproject/leaf-1111" {
		t.Errorf("Extra[memo] = %q, want the quoted value preserved", memo.Extra["memo"])
	}
}

// A child naming a parent that exists nowhere refuses the whole migration
// with nothing written: the legacy directory is imported through the same
// boundary every write passes, not copied around it.
func TestInitRefusesToImportAChildOfAMissingParent(t *testing.T) {
	centralDir, err := initWithLocalTickets(t, "orphanproject", map[string][]byte{
		"fine-1111.md":   ticketFile("fine-1111", "Fine", ""),
		"orphan-2222.md": ticketFile("orphan-2222", "Orphan", "nope-9999"),
	})
	if err == nil || !contains(err.Error(), "migrate .tickets:") || !contains(err.Error(), "orphan-2222") {
		t.Fatalf("runInit = %v, want the migration refused naming the orphan", err)
	}
	entries, _ := os.ReadDir(centralDir)
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".md" {
			t.Errorf("refused migration wrote %s to the central store", e.Name())
		}
	}
}

// A migration is not a finish: a legacy done ticket whose file never recorded
// completed lands with no closed date, and one that did keeps it, rather than
// either being dated by the import.
func TestInitImportCarriesCompletedAsTheFileHeldIt(t *testing.T) {
	_, err := initWithLocalTickets(t, "datedproject", map[string][]byte{
		"undated-1111.md": []byte("---\nid: undated-1111\nstatus: done\ntype: feature\npriority: 2\ncreated: 2024-01-01T00:00:00Z\n---\n\n# Undated\n"),
		"dated-2222.md":   []byte("---\nid: dated-2222\nstatus: done\ntype: feature\npriority: 2\ncreated: 2024-01-01T00:00:00Z\ncompleted: 2024-01-03T00:00:00Z\n---\n\n# Dated\n"),
		"fresh-3333.md":   ticketFile("fresh-3333", "Fresh", ""),
	})
	if err != nil {
		t.Fatalf("runInit with .tickets: %v", err)
	}

	rows := captureQuery(t)
	if len(rows) != 3 {
		t.Fatalf("query after import = %v, want the three imported tickets", rows)
	}
	if v, ok := rows["undated-1111"]["closed"]; ok {
		t.Errorf("imported undated done ticket carries closed = %v, want absent", v)
	}
	if got := rows["dated-2222"]["closed"]; got != "2024-01-03T00:00:00Z" {
		t.Errorf("imported dated done ticket closed = %v, want the file's 2024-01-03T00:00:00Z", got)
	}
}

func TestTicketsDirCentral(t *testing.T) {
	home := setupTestHome(t)

	centralRoot := filepath.Join(home, "central")

	// Create a project directory
	projDir := filepath.Join(home, "myproject")
	os.MkdirAll(projDir, 0o755)

	// Create config pointing to central store
	cfg := project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{
		"myproject": {
			Path:  projDir,
			Store: "central",
		},
	}}
	project.Save(cfg)

	// Create central store directory
	centralDir := filepath.Join(centralRoot, "tickets", "myproject")
	os.MkdirAll(centralDir, 0o755)

	// Resolution should find the central store
	// We need to be in the project directory for this to work
	oldDir, _ := os.Getwd()
	os.Chdir(projDir)
	defer os.Chdir(oldDir)

	dir, _, err := resolveTicketsDir()
	if err != nil {
		t.Fatalf("resolveTicketsDir should resolve a central store project: %v", err)
	}
	if dir != centralDir {
		t.Errorf("resolveTicketsDir = %q, want %q", dir, centralDir)
	}
}

func TestTicketsDirNoLocalPath(t *testing.T) {
	home := setupTestHome(t)

	centralRoot := filepath.Join(home, "central")
	os.MkdirAll(filepath.Join(centralRoot, "tickets", "ticket"), 0o755)

	// Write local config with central_root but no project path
	localCfg := project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}}
	project.Save(localCfg)

	// Write shared config with project
	sharedData := []byte("projects:\n    ticket:\n        store: central\n")
	os.WriteFile(filepath.Join(centralRoot, "config.yaml"), sharedData, 0o644)

	// Resolution should go via git remote
	// Since we're in the ticket repo, git remote gives us "ticket"
	oldDir, _ := os.Getwd()
	projDir := filepath.Join(home, "fakerepo")
	os.MkdirAll(projDir, 0o755)
	runGit(t, projDir, "init")
	runGit(t, projDir, "config", "user.email", "t@t.com")
	runGit(t, projDir, "config", "user.name", "t")
	os.Chdir(projDir)
	defer os.Chdir(oldDir)

	// Resolution goes via ResolveName (dirname fallback)
	// which matches the shared config's "ticket" project... but our dir
	// is "fakerepo" not "ticket". Let's use a dir named "ticket".
	projDir2 := filepath.Join(home, "ticket")
	os.MkdirAll(projDir2, 0o755)
	runGit(t, projDir2, "init")
	runGit(t, projDir2, "config", "user.email", "t@t.com")
	runGit(t, projDir2, "config", "user.name", "t")
	os.Chdir(projDir2)

	dir, _, err := resolveTicketsDir()
	if err != nil {
		t.Fatalf("resolveTicketsDir should resolve via shared config + dirname: %v", err)
	}
	expected := filepath.Join(centralRoot, "tickets", "ticket")
	if dir != expected {
		t.Errorf("resolveTicketsDir = %q, want %q", dir, expected)
	}
}

func TestInitProjectFlag(t *testing.T) {
	home := setupTestHome(t)

	cfg := project.Config{Projects: map[string]project.ProjectConfig{}}
	dir := filepath.Join(home, "somedir")
	os.MkdirAll(dir, 0o755)

	name, source := project.ResolveName(cfg, dir, "custom-name")
	if name != "custom-name" {
		t.Errorf("name = %q, want custom-name", name)
	}
	if source != "flag" {
		t.Errorf("source = %q, want flag", source)
	}
}

func TestInitNonInteractive(t *testing.T) {
	home := setupTestHome(t)

	centralRoot := filepath.Join(home, "central")
	os.MkdirAll(centralRoot, 0o755)
	cfg := project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}}
	project.Save(cfg)

	projDir := filepath.Join(home, "niproject")
	os.MkdirAll(projDir, 0o755)
	runGit(t, projDir, "init")
	runGit(t, projDir, "config", "user.email", "test@test.com")
	runGit(t, projDir, "config", "user.name", "test")

	oldDir, _ := os.Getwd()
	os.Chdir(projDir)
	defer os.Chdir(oldDir)

	// Call runInit directly via the cobra command's RunE
	initCmd.Flags().Set("yes", "true")
	initCmd.Flags().Set("project", "niproject")
	defer func() {
		initCmd.Flags().Set("yes", "false")
		initCmd.Flags().Set("project", "")
	}()

	if err := runInit(initCmd, nil); err != nil {
		t.Fatalf("runInit --yes: %v", err)
	}

	cfg, err := project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p, ok := cfg.Projects["niproject"]
	if !ok {
		t.Fatal("project not found in config after --yes init")
	}
	if p.Store != "central" {
		t.Errorf("store = %q, want central", p.Store)
	}
	// Registration turns the commit journal on: both flags off is what made the
	// journal inert for every project on the machine, and it was hardcoded here
	// rather than chosen.
	if !p.AutoLink || !p.AutoClose {
		t.Errorf("auto_link = %t, auto_close = %t, want both true", p.AutoLink, p.AutoClose)
	}
}

func TestInitRefusesRootBinding(t *testing.T) {
	home := setupTestHome(t)

	centralRoot := filepath.Join(home, "central")
	os.MkdirAll(centralRoot, 0o755)
	cfg := project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}}
	project.Save(cfg)

	projDir := filepath.Join(home, "ideas")
	os.MkdirAll(projDir, 0o755)
	oldDir, _ := os.Getwd()
	os.Chdir(projDir)
	defer os.Chdir(oldDir)

	initCmd.Flags().Set("yes", "true")
	initCmd.Flags().Set("project", project.RootNamespace)
	defer func() {
		initCmd.Flags().Set("yes", "false")
		initCmd.Flags().Set("project", "")
	}()

	err := runInit(initCmd, nil)
	if err == nil || !contains(err.Error(), "Root has no repository") {
		t.Fatalf("init --project _root: want the Root binding refusal, got %v", err)
	}
	// Refused before anything is made: no directory to collide with at
	// activation, and no config entry binding Root to this checkout.
	if _, err := os.Stat(filepath.Join(centralRoot, "tickets", project.RootNamespace)); !os.IsNotExist(err) {
		t.Errorf("refused init created the _root directory (stat err: %v)", err)
	}
	cfg, err = project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := cfg.Projects[project.RootNamespace]; ok {
		t.Error("refused init registered _root in config")
	}
}

// `tk init` is re-runnable, and it replaces the whole project entry: the
// registration date it does not write on a re-run has to survive the second run.
func TestInitRerunPreservesRegistration(t *testing.T) {
	home := setupTestHome(t)

	centralRoot := filepath.Join(home, "central")
	os.MkdirAll(centralRoot, 0o755)
	project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}})

	projDir := filepath.Join(home, "riproject")
	os.MkdirAll(projDir, 0o755)
	runGit(t, projDir, "init")
	runGit(t, projDir, "config", "user.email", "test@test.com")
	runGit(t, projDir, "config", "user.name", "test")

	oldDir, _ := os.Getwd()
	os.Chdir(projDir)
	defer os.Chdir(oldDir)

	initCmd.Flags().Set("yes", "true")
	initCmd.Flags().Set("project", "riproject")
	defer func() {
		initCmd.Flags().Set("yes", "false")
		initCmd.Flags().Set("project", "")
	}()

	if err := runInit(initCmd, nil); err != nil {
		t.Fatalf("runInit: %v", err)
	}

	cfg, err := project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	registeredAt := cfg.Projects["riproject"].RegisteredAt
	if registeredAt == "" {
		t.Fatal("registration recorded no date")
	}

	if err := runInit(initCmd, nil); err != nil {
		t.Fatalf("runInit again: %v", err)
	}

	reloaded, err := project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	again := reloaded.Projects["riproject"]
	if again.RegisteredAt != registeredAt {
		t.Errorf("registered_at = %q, want the original %q", again.RegisteredAt, registeredAt)
	}
}

// verify_timeout and verify_checkouts are hand-set, machine-local opt-ins of the
// same kind: dropping them on a re-run would silently restore the 120s default
// the project moved away from, and refuse the checkouts it named.
func TestInitRerunPreservesVerifySettings(t *testing.T) {
	home := setupTestHome(t)

	centralRoot := filepath.Join(home, "central")
	os.MkdirAll(centralRoot, 0o755)
	project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}})

	projDir := filepath.Join(home, "vtproject")
	os.MkdirAll(projDir, 0o755)
	runGit(t, projDir, "init")
	runGit(t, projDir, "config", "user.email", "test@test.com")
	runGit(t, projDir, "config", "user.name", "test")

	oldDir, _ := os.Getwd()
	os.Chdir(projDir)
	defer os.Chdir(oldDir)

	initCmd.Flags().Set("yes", "true")
	initCmd.Flags().Set("project", "vtproject")
	defer func() {
		initCmd.Flags().Set("yes", "false")
		initCmd.Flags().Set("project", "")
	}()

	if err := runInit(initCmd, nil); err != nil {
		t.Fatalf("runInit: %v", err)
	}

	cfg, err := project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	p := cfg.Projects["vtproject"]
	p.VerifyTimeout = "300s"
	p.VerifyCheckouts = []string{"/clones/vtproject"}
	cfg.UpsertProject("vtproject", p)
	if err := project.Save(cfg); err != nil {
		t.Fatalf("Save: %v", err)
	}

	if err := runInit(initCmd, nil); err != nil {
		t.Fatalf("runInit again: %v", err)
	}

	reloaded, err := project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	timeout, err := project.VerifyTimeout(reloaded, "vtproject")
	if err != nil {
		t.Fatalf("VerifyTimeout: %v", err)
	}
	if timeout != 300*time.Second {
		t.Errorf("verify_timeout = %s, want 300s — re-running init cleared it", timeout)
	}
	if got := reloaded.Projects["vtproject"].VerifyCheckouts; !slices.Equal(got, []string{"/clones/vtproject"}) {
		t.Errorf("verify_checkouts = %q, want the entry set before init re-ran", got)
	}
}

// auto_link and auto_close default on only for a new registration, which
// TestInitNonInteractive pins. A re-run keeps the pair the project holds:
// resetting it would undo a journaling opt-out, and the README sends a
// registered repo with a stale .tickets/ to `tk init`. The mixed pairs are
// deliberate link-only and close-only choices and survive the same way.
func TestInitRerunPreservesJournalFlags(t *testing.T) {
	cases := []struct {
		name                string
		autoLink, autoClose bool
	}{
		{"both off", false, false},
		{"link only", true, false},
		{"close only", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := setupTestHome(t)

			centralRoot := filepath.Join(home, "central")
			os.MkdirAll(centralRoot, 0o755)
			project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}})

			projDir := filepath.Join(home, "jfproject")
			os.MkdirAll(projDir, 0o755)
			runGit(t, projDir, "init")
			runGit(t, projDir, "config", "user.email", "test@test.com")
			runGit(t, projDir, "config", "user.name", "test")

			oldDir, _ := os.Getwd()
			os.Chdir(projDir)
			defer os.Chdir(oldDir)

			initCmd.Flags().Set("yes", "true")
			initCmd.Flags().Set("project", "jfproject")
			defer func() {
				initCmd.Flags().Set("yes", "false")
				initCmd.Flags().Set("project", "")
			}()

			if err := runInit(initCmd, nil); err != nil {
				t.Fatalf("runInit: %v", err)
			}

			cfg, err := project.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			p := cfg.Projects["jfproject"]
			p.AutoLink = tc.autoLink
			p.AutoClose = tc.autoClose
			cfg.UpsertProject("jfproject", p)
			if err := project.Save(cfg); err != nil {
				t.Fatalf("Save: %v", err)
			}

			if err := runInit(initCmd, nil); err != nil {
				t.Fatalf("runInit again: %v", err)
			}

			reloaded, err := project.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			again := reloaded.Projects["jfproject"]
			if again.AutoLink != tc.autoLink || again.AutoClose != tc.autoClose {
				t.Errorf("after re-run auto_link = %t, auto_close = %t, want %t, %t",
					again.AutoLink, again.AutoClose, tc.autoLink, tc.autoClose)
			}
		})
	}
}

// An entry without `store: central` is an unregistered project, so `tk init`
// for it is a new registration: its false flags are what the pre-journal
// default left behind, not an opt-out, and carrying them would register the
// project with journaling off.
func TestInitRegisteringUncentralEntryTurnsJournalOn(t *testing.T) {
	cases := []struct {
		name  string
		store string
	}{
		{"local-only entry", ""},
		{"legacy store local", "local"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			home := setupTestHome(t)

			projDir := filepath.Join(home, "ucproject")
			os.MkdirAll(projDir, 0o755)
			runGit(t, projDir, "init")
			runGit(t, projDir, "config", "user.email", "test@test.com")
			runGit(t, projDir, "config", "user.name", "test")

			centralRoot := filepath.Join(home, "central")
			os.MkdirAll(centralRoot, 0o755)
			project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{
				"ucproject": {Path: projDir, Store: tc.store},
			}})
			cfg, err := project.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			seeded, ok := cfg.Projects["ucproject"]
			if !ok || seeded.Store != tc.store || seeded.AutoLink || seeded.AutoClose {
				t.Fatalf("seeded entry = %+v (present %t), want store %q with both flags off", seeded, ok, tc.store)
			}

			oldDir, _ := os.Getwd()
			os.Chdir(projDir)
			defer os.Chdir(oldDir)

			initCmd.Flags().Set("yes", "true")
			initCmd.Flags().Set("project", "ucproject")
			defer func() {
				initCmd.Flags().Set("yes", "false")
				initCmd.Flags().Set("project", "")
			}()

			if err := runInit(initCmd, nil); err != nil {
				t.Fatalf("runInit: %v", err)
			}

			reloaded, err := project.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			p := reloaded.Projects["ucproject"]
			if p.Store != "central" {
				t.Errorf("store = %q, want central", p.Store)
			}
			if !p.AutoLink || !p.AutoClose {
				t.Errorf("auto_link = %t, auto_close = %t, want both true for a new registration", p.AutoLink, p.AutoClose)
			}
		})
	}
}

// TestInitUnderStoreRootOverrideLeavesEnclosingRepoAlone holds `tk init` to the
// documented "nothing is committed or pushed" under TK_STORE_ROOT. Running the
// bootstrap against an override root nested inside another repo would stage and
// commit the sandbox's own store files into that repo, so the bootstrap is
// skipped entirely. The enclosing repo here is built under t.TempDir: no test
// may reach the machine's own store.
func TestInitUnderStoreRootOverrideLeavesEnclosingRepoAlone(t *testing.T) {
	setupTestHome(t)

	enclosing := t.TempDir()
	runGit(t, enclosing, "init")
	runGit(t, enclosing, "config", "user.email", "test@test.com")
	runGit(t, enclosing, "config", "user.name", "test")
	tracked := filepath.Join(enclosing, "tracked.txt")
	os.WriteFile(tracked, []byte("committed\n"), 0o644)
	runGit(t, enclosing, "add", "-A")
	runGit(t, enclosing, "commit", "-m", "initial")

	// Uncommitted work of the kind the bootstrap would sweep up.
	os.WriteFile(tracked, []byte("uncommitted edit\n"), 0o644)
	os.WriteFile(filepath.Join(enclosing, ".env"), []byte("SECRET\n"), 0o644)

	override := filepath.Join(enclosing, "sandbox")
	os.MkdirAll(override, 0o755)
	t.Setenv(project.StoreRootEnv, override)

	oldDir, _ := os.Getwd()
	os.Chdir(enclosing)
	defer os.Chdir(oldDir)

	initCmd.Flags().Set("yes", "true")
	initCmd.Flags().Set("project", "sandbox")
	defer func() {
		initCmd.Flags().Set("yes", "false")
		initCmd.Flags().Set("project", "")
	}()

	if err := runInit(initCmd, nil); err != nil {
		t.Fatalf("runInit under the override: %v", err)
	}

	// The project must still register — a harness needs `tk init` to work
	// under the override, because central writes to unregistered projects are
	// refused.
	cfg, err := project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if p, ok := cfg.Projects["sandbox"]; !ok || p.Store != "central" {
		t.Errorf("sandbox project = %+v (present=%v), want store: central", p, ok)
	}

	count, _ := execCommand("git", "-C", enclosing, "rev-list", "--count", "HEAD")
	if count != "1" {
		t.Errorf("enclosing repo has %s commits, want 1: init committed under the override", count)
	}
	staged, _ := execCommand("git", "-C", enclosing, "diff", "--cached", "--name-only")
	if staged != "" {
		t.Errorf("enclosing repo has staged paths %q, want none", staged)
	}
}

// TestInitBootstrapGitNestedStoreStagesOnlyStorePaths pins the bootstrap's
// pathspec on every git operation it runs. `-C` sets the working directory but
// not the pathspec, so a pathspec-less `add -A` swept the enclosing repo's
// entire worktree — unrelated in-progress edits and untracked files such as
// .env — into the store's init commit, and a pathspec-less commit did the same
// with anything the repo's owner had already staged. The enclosing repo here is
// built under t.TempDir: no test may reach the machine's own store.
func TestInitBootstrapGitNestedStoreStagesOnlyStorePaths(t *testing.T) {
	setupTestHome(t)

	enclosing := t.TempDir()
	runGit(t, enclosing, "init")
	runGit(t, enclosing, "config", "user.email", "test@test.com")
	runGit(t, enclosing, "config", "user.name", "test")
	tracked := filepath.Join(enclosing, "tracked.txt")
	os.WriteFile(tracked, []byte("committed\n"), 0o644)
	runGit(t, enclosing, "add", "-A")
	runGit(t, enclosing, "commit", "-m", "initial")

	// Unrelated in-progress work the bootstrap must not touch: an edit left in
	// the worktree, a file the repo's owner had already staged, and a file that
	// is never staged at all — `add -A` swept up all three.
	os.WriteFile(tracked, []byte("uncommitted edit\n"), 0o644)
	os.WriteFile(filepath.Join(enclosing, ".env"), []byte("SECRET\n"), 0o644)
	runGit(t, enclosing, "add", ".env")
	os.WriteFile(filepath.Join(enclosing, "scratch.txt"), []byte("untracked\n"), 0o644)

	storeRoot := filepath.Join(enclosing, "store")
	os.MkdirAll(filepath.Join(storeRoot, "tickets", "myproject"), 0o755)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "myproject", "ticket-1234.md"),
		[]byte("---\ntitle: Test\n---\n"), 0o644)
	os.WriteFile(filepath.Join(storeRoot, "config.yaml"), []byte("projects: {}\n"), 0o644)

	if err := bootstrapCentralStoreGit(storeRoot); err != nil {
		t.Fatalf("bootstrapCentralStoreGit: %v", err)
	}

	committed, _ := execCommand("git", "-C", enclosing, "show", "--name-only", "--pretty=format:", "HEAD")
	for _, name := range []string{"tracked.txt", ".env", "scratch.txt"} {
		if contains(committed, name) {
			t.Errorf("commit contains enclosing repo path %q; committed files:\n%s", name, committed)
		}
	}
	for _, name := range []string{"store/tickets/myproject/ticket-1234.md", "store/config.yaml"} {
		if !contains(committed, name) {
			t.Errorf("commit missing store path %q; committed files:\n%s", name, committed)
		}
	}

	// The enclosing repo's own work stays exactly as its owner left it: .env
	// still staged and uncommitted, tracked.txt's edit still only in the
	// worktree, scratch.txt still untracked.
	staged, _ := execCommand("git", "-C", enclosing, "diff", "--cached", "--name-only")
	if staged != ".env" {
		t.Errorf("enclosing repo staged paths = %q, want %q", staged, ".env")
	}
	if head, _ := execCommand("git", "-C", enclosing, "show", "HEAD:tracked.txt"); head != "committed" {
		t.Errorf("tracked.txt at HEAD = %q, want the original content", head)
	}
	untracked, _ := execCommand("git", "-C", enclosing, "ls-files", "--others", "--exclude-standard")
	if !contains(untracked, "scratch.txt") {
		t.Errorf("scratch.txt is no longer untracked; untracked files:\n%s", untracked)
	}
}

// TestInitBootstrapGitMissingSharedConfig covers a central root whose
// config.yaml is absent — `git add` on a pathspec that matches nothing is a
// hard error, so the bootstrap must skip the missing path rather than fail.
func TestInitBootstrapGitMissingSharedConfig(t *testing.T) {
	home := setupTestHome(t)

	storeRoot := filepath.Join(home, "central")
	os.MkdirAll(filepath.Join(storeRoot, "tickets", "myproject"), 0o755)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "myproject", "ticket-1234.md"),
		[]byte("---\ntitle: Test\n---\n"), 0o644)

	if err := bootstrapCentralStoreGit(storeRoot); err != nil {
		t.Fatalf("bootstrapCentralStoreGit without config.yaml: %v", err)
	}

	committed, _ := execCommand("git", "-C", storeRoot, "show", "--name-only", "--pretty=format:", "HEAD")
	if !contains(committed, "tickets/myproject/ticket-1234.md") {
		t.Errorf("commit missing the ticket file; committed files:\n%s", committed)
	}
	if contains(committed, "config.yaml") {
		t.Errorf("commit contains config.yaml, which never existed; committed files:\n%s", committed)
	}
}

// TestInitBootstrapGitIgnoredStoreRoot pins the one case the pathspec'd add
// fails loudly where `add -A` used to succeed badly: an enclosing repo whose
// .gitignore covers the store root. `git add -- tickets/` exits non-zero there,
// so the bootstrap must return the error — and init abort before registering —
// rather than report success on a store the enclosing repo would never keep.
// The enclosing repo here is built under t.TempDir: no test may reach the
// machine's own store.
func TestInitBootstrapGitIgnoredStoreRoot(t *testing.T) {
	setupTestHome(t)

	enclosing := t.TempDir()
	runGit(t, enclosing, "init")
	runGit(t, enclosing, "config", "user.email", "test@test.com")
	runGit(t, enclosing, "config", "user.name", "test")
	os.WriteFile(filepath.Join(enclosing, ".gitignore"), []byte("store/\n"), 0o644)
	runGit(t, enclosing, "add", ".gitignore")
	runGit(t, enclosing, "commit", "-m", "initial")

	storeRoot := filepath.Join(enclosing, "store")
	os.MkdirAll(filepath.Join(storeRoot, "tickets", "myproject"), 0o755)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "myproject", "ticket-1234.md"),
		[]byte("---\ntitle: Test\n---\n"), 0o644)
	os.WriteFile(filepath.Join(storeRoot, "config.yaml"), []byte("projects: {}\n"), 0o644)

	err := bootstrapCentralStoreGit(storeRoot)
	if err == nil {
		t.Fatal("bootstrapCentralStoreGit on an ignored store root returned nil, want an error")
	}
	if !contains(err.Error(), "tickets/") {
		t.Errorf("error does not name the path it failed on: %v", err)
	}
	if !contains(err.Error(), "ignored") {
		t.Errorf("error does not report the .gitignore as the cause: %v", err)
	}
}

func TestInitBootstrapGitConfigIdentity(t *testing.T) {
	home := setupTestHome(t)

	// Set custom git identity in config
	cfg := project.Config{
		GitEmail: "custom@example.com",
		GitName:  "Custom User",
		Projects: map[string]project.ProjectConfig{},
	}
	project.Save(cfg)

	centralRoot := filepath.Join(home, ".tickets")
	os.MkdirAll(centralRoot, 0o755)

	err := bootstrapCentralStoreGit(centralRoot)
	if err != nil {
		t.Fatalf("bootstrapCentralStoreGit: %v", err)
	}

	email, _ := execCommand("git", "-C", centralRoot, "config", "--get", "user.email")
	if email != "custom@example.com" {
		t.Errorf("git email = %q, want custom@example.com", email)
	}

	name, _ := execCommand("git", "-C", centralRoot, "config", "--get", "user.name")
	if name != "Custom User" {
		t.Errorf("git name = %q, want Custom User", name)
	}
}

func runGit(t *testing.T, dir string, args ...string) {
	t.Helper()
	allArgs := append([]string{"-C", dir}, args...)
	out, err := execCommand("git", allArgs...)
	if err != nil {
		t.Fatalf("git %v: %v (%s)", args, err, out)
	}
}

// initIn runs `tk init --yes` from dir with the given --project, and returns
// what it printed on stderr and the error it ended with.
func initIn(t *testing.T, dir, projectName string) (string, error) {
	t.Helper()
	oldDir, _ := os.Getwd()
	os.Chdir(dir)
	defer os.Chdir(oldDir)

	initCmd.Flags().Set("yes", "true")
	initCmd.Flags().Set("project", projectName)
	defer func() {
		initCmd.Flags().Set("yes", "false")
		initCmd.Flags().Set("project", "")
	}()

	oldStderr := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	err := runInit(initCmd, nil)
	w.Close()
	os.Stderr = oldStderr
	stderr, _ := io.ReadAll(r)
	return string(stderr), err
}

// gitRepo makes a git repository at dir, with origin set to remote when it is
// not empty.
func gitRepo(t *testing.T, dir, remote string) {
	t.Helper()
	os.MkdirAll(dir, 0o755)
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "test")
	if remote != "" {
		runGit(t, dir, "remote", "add", "origin", remote)
	}
}

func TestInitLowercasesADerivedNameOutsideTheRule(t *testing.T) {
	for _, tc := range []struct {
		name, dir, remote string
	}{
		{"git remote", "checkout", "git@github.com:someone/NextBoard.git"},
		{"directory basename", "NextBoard", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := setupTestHome(t)
			centralRoot := filepath.Join(home, "central")
			os.MkdirAll(centralRoot, 0o755)
			project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}})
			repo := filepath.Join(home, tc.dir)
			gitRepo(t, repo, tc.remote)

			stderr, err := initIn(t, repo, "")
			if err != nil {
				t.Fatalf("runInit: %v", err)
			}
			if !contains(stderr, `"NextBoard"`) || !contains(stderr, `lowercased to "nextboard"`) {
				t.Errorf("stderr should say the name was lowercased, got %q", stderr)
			}
			cfg, err := project.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if !project.CentralRegistered(cfg, "nextboard") {
				t.Errorf("nextboard not registered: %+v", cfg.Projects)
			}
			if _, ok := cfg.Projects["NextBoard"]; ok {
				t.Errorf("the mixed-case name was registered too: %+v", cfg.Projects)
			}
		})
	}
}

func TestInitRefusesANameOutsideTheRule(t *testing.T) {
	for _, tc := range []struct {
		name, dir, remote, flag string
	}{
		{"derived, still invalid lowercased", "checkout", "git@github.com:someone/Next_Board.git", ""},
		{"explicit --project", "checkout", "", "NextBoard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// First-time setup, so the central root's own save is among the
			// writes a refusal has to come before.
			home := setupTestHome(t)
			centralRoot := filepath.Join(home, "central")
			repo := filepath.Join(home, tc.dir)
			gitRepo(t, repo, tc.remote)
			initCmd.Flags().Set("central-root", centralRoot)
			defer initCmd.Flags().Set("central-root", "")

			_, err := initIn(t, repo, tc.flag)
			if err == nil || !contains(err.Error(), project.NamePattern) {
				t.Fatalf("runInit = %v, want a refusal naming the rule", err)
			}
			localConfig, _ := project.ConfigPath()
			if _, err := os.Stat(localConfig); !os.IsNotExist(err) {
				t.Errorf("refused init wrote %s (stat err: %v)", localConfig, err)
			}
			if _, err := os.Stat(centralRoot); !os.IsNotExist(err) {
				t.Errorf("refused init wrote the central root %s (stat err: %v)", centralRoot, err)
			}
		})
	}
}

// A name registered before the rule keeps working: the config loads, the
// project's tickets read and write, and re-running init in its checkout keeps
// the name rather than registering a lowercase twin on the same directory.
func TestANameRegisteredOutsideTheRuleStillWorks(t *testing.T) {
	home := setupTestHome(t)
	centralRoot := filepath.Join(home, "central")
	repo := filepath.Join(home, "NextBoard")
	gitRepo(t, repo, "")
	if err := project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{
		"NextBoard": {Path: repo, Store: "central", AutoLink: true, AutoClose: true},
	}}); err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(centralRoot, "tickets", "NextBoard"), 0o755)

	cfg, err := project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !project.CentralRegistered(cfg, "NextBoard") {
		t.Fatalf("NextBoard not registered after load: %+v", cfg.Projects)
	}

	dir, name, err := resolveFor(t, repo)
	if err != nil || name != "NextBoard" {
		t.Fatalf("resolve = (%q, %q, %v), want the NextBoard store", dir, name, err)
	}
	store := ticket.NewProjectFileStore(dir, name)
	mkCentral(t, store, "nb-1111", ticket.TypeFeature, ticket.StatusReady, "")
	if _, err := ticket.NewMultiStore(filepath.Join(centralRoot, "tickets")).Get("NextBoard/nb-1111"); err != nil {
		t.Fatalf("read back NextBoard/nb-1111 across the store: %v", err)
	}
	got, err := store.Get("nb-1111")
	if err != nil {
		t.Fatalf("read back nb-1111: %v", err)
	}
	got.Status = ticket.StatusOpen
	if err := store.Update(got); err != nil {
		t.Fatalf("write nb-1111: %v", err)
	}
	if got, err := store.Get("nb-1111"); err != nil || got.Status != ticket.StatusOpen {
		t.Errorf("nb-1111 after update = %+v, %v; want status open", got, err)
	}

	stderr, err := initIn(t, repo, "")
	if err != nil {
		t.Fatalf("re-running init in the NextBoard checkout: %v", err)
	}
	if stderr != "" {
		t.Errorf("re-run printed %q on stderr, want nothing", stderr)
	}
	cfg, err = project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := cfg.Projects["nextboard"]; ok || !project.CentralRegistered(cfg, "NextBoard") {
		t.Errorf("re-run changed the registration: %+v", cfg.Projects)
	}
}

// A name the central store registers outside the rule is joined by the derived
// name that matches it exactly, as before the rule — from a checkout this
// machine never registered, and from first-time setup against that store —
// rather than lowercased into a second namespace on the same directory.
func TestInitJoinsARegistrationOutsideTheRuleByItsDerivedName(t *testing.T) {
	shared := []byte("projects:\n    NextBoard:\n        store: central\n        auto_link: true\n        auto_close: true\n")
	for _, firstTime := range []bool{false, true} {
		t.Run(fmt.Sprintf("first-time setup %t", firstTime), func(t *testing.T) {
			home := setupTestHome(t)
			centralRoot := filepath.Join(home, "central")
			os.MkdirAll(centralRoot, 0o755)
			if firstTime {
				initCmd.Flags().Set("central-root", centralRoot)
				defer initCmd.Flags().Set("central-root", "")
			} else {
				project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}})
			}
			if err := os.WriteFile(filepath.Join(centralRoot, "config.yaml"), shared, 0o644); err != nil {
				t.Fatal(err)
			}
			repo := filepath.Join(home, "checkout")
			gitRepo(t, repo, "git@github.com:someone/NextBoard.git")

			stderr, err := initIn(t, repo, "")
			if err != nil {
				t.Fatalf("runInit: %v", err)
			}
			if stderr != "" {
				t.Errorf("joining printed %q on stderr, want nothing", stderr)
			}
			cfg, err := project.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if _, ok := cfg.Projects["nextboard"]; ok {
				t.Errorf("init registered a lowercase twin: %+v", cfg.Projects)
			}
			p := cfg.Projects["NextBoard"]
			if !project.CentralRegistered(cfg, "NextBoard") || p.Path != project.DetectProjectPath(repo) {
				t.Errorf("NextBoard = %+v, want it registered at this checkout", p)
			}
		})
	}
}

// A name that would register beside a project differing from it only in case
// is refused, naming that project and the rename: the two would share one
// store directory on a case-insensitive filesystem.
func TestInitRefusesANameDifferingOnlyInCaseFromARegistration(t *testing.T) {
	for _, tc := range []struct{ name, remote, flag string }{
		{"derived", "git@github.com:someone/Nextboard.git", ""},
		{"explicit --project", "", "nextboard"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := setupTestHome(t)
			centralRoot := filepath.Join(home, "central")
			os.MkdirAll(centralRoot, 0o755)
			project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{
				"NextBoard": {Path: filepath.Join(home, "elsewhere"), Store: "central"},
			}})
			repo := filepath.Join(home, "checkout")
			gitRepo(t, repo, tc.remote)

			_, err := initIn(t, repo, tc.flag)
			if err == nil || !contains(err.Error(), `"NextBoard"`) || !contains(err.Error(), "tk project rename") {
				t.Fatalf("runInit = %v, want a refusal naming NextBoard and the rename", err)
			}
			cfg, err := project.Load()
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if _, ok := cfg.Projects["nextboard"]; ok {
				t.Errorf("refused init registered nextboard: %+v", cfg.Projects)
			}
		})
	}
}

// A config entry matched by path but never registered with the central store
// is a new registration, so its name is held to the rule like a derived one;
// the registration replaces the entry, carrying what init does not own.
func TestInitLowercasesAnUnregisteredEntryMatchedByPath(t *testing.T) {
	home := setupTestHome(t)
	centralRoot := filepath.Join(home, "central")
	os.MkdirAll(centralRoot, 0o755)
	repo := filepath.Join(home, "checkout")
	gitRepo(t, repo, "")
	project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{
		"NextBoard": {Path: repo, VerifyTimeout: "300s", VerifyCheckouts: []string{"/clones/nextboard"}},
	}})

	stderr, err := initIn(t, repo, "")
	if err != nil {
		t.Fatalf("runInit: %v", err)
	}
	if !contains(stderr, `lowercased to "nextboard"`) {
		t.Errorf("stderr should say the name was lowercased, got %q", stderr)
	}
	cfg, err := project.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if _, ok := cfg.Projects["NextBoard"]; ok {
		t.Errorf("the unregistered entry was left beside its registration: %+v", cfg.Projects)
	}
	p := cfg.Projects["nextboard"]
	if !project.CentralRegistered(cfg, "nextboard") || p.VerifyTimeout != "300s" || !slices.Equal(p.VerifyCheckouts, []string{"/clones/nextboard"}) {
		t.Errorf("nextboard = %+v, want registered with verify_timeout and verify_checkouts carried over", p)
	}
}

// A project registered after the store was activated is catalogued as a project
// and marked in the same init, so the store stays activated rather than drifting
// from its inventory until someone re-runs `tk activate`.
func TestInitInActivatedStoreCataloguesAndMarksTheNamespace(t *testing.T) {
	home := setupTestHome(t)
	centralRoot := filepath.Join(home, "central")
	os.MkdirAll(centralRoot, 0o755)
	project.Save(project.Config{CentralRoot: centralRoot, Projects: map[string]project.ProjectConfig{}})

	first := filepath.Join(home, "first")
	gitRepo(t, first, "")
	if _, err := initIn(t, first, "first"); err != nil {
		t.Fatalf("init first: %v", err)
	}
	// Before activation init writes no catalog: that is activation's to write.
	if _, err := os.Stat(ticket.CatalogPath(centralRoot)); !os.IsNotExist(err) {
		t.Fatalf("init in a preactivation store wrote %s (stat: %v)", ticket.CatalogPath(centralRoot), err)
	}
	if _, err := runActivateWith(t); err != nil {
		t.Fatalf("activate: %v", err)
	}

	late := filepath.Join(home, "late")
	gitRepo(t, late, "")
	if _, err := initIn(t, late, "late"); err != nil {
		t.Fatalf("init late: %v", err)
	}

	out, err := runActivateWith(t, "dry-run", "true")
	if err != nil {
		t.Fatalf("activate --dry-run: %v", err)
	}
	if !contains(out, "already activated") {
		t.Errorf("activate --dry-run after init = %q, want already activated", out)
	}
	cat, err := ticket.LoadCatalog(centralRoot)
	if err != nil {
		t.Fatal(err)
	}
	if got := cat.Namespaces["late"].Kind; got != ticket.KindProject {
		t.Errorf("catalog kind for late = %q, want %q", got, ticket.KindProject)
	}
	if _, err := os.Stat(filepath.Join(centralRoot, "tickets", "late", ticket.NamespaceMarker)); err != nil {
		t.Errorf("late has no %s marker: %v", ticket.NamespaceMarker, err)
	}
}
