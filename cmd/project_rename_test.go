package cmd

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// renameCatalog catalogues both projects, with a hand-written comment the
// rename has to keep, and requires cross-project parents so a ticket in ingress
// can be a child of NextBoard's epic.
const renameCatalog = `required_features:
  - cross-project-parents
# Hand-written: kept across a rename.
namespaces:
  ingress:
    kind: project
  NextBoard:
    kind: project
`

// renameFixture is a central store with NextBoard, a project registered before
// the name rule, beside ingress, whose ticket names NextBoard's tickets in
// every reference field and in its prose. Returns the central root and
// NextBoard's checkout.
func renameFixture(t *testing.T) (string, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	repo := t.TempDir()
	cfg := project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"NextBoard": {Path: repo, VerifyTimeout: "5m", VerifyCheckouts: []string{"/clones/nextboard"}, Store: "central", AutoLink: true, AutoClose: true, RegisteredAt: "2026-11-28T01:58:33Z"},
			"ingress":   {Path: t.TempDir(), Store: "central", AutoLink: true, AutoClose: true},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}
	writeFile(t, ticket.CatalogPath(root), renameCatalog)
	front := func(id, status, typ, extra string) string {
		return "---\nid: " + id + "\nstatus: " + status + "\ndeps: []\nlinks: []\ncreated: 2026-11-28T00:00:00Z\ntype: " + typ + "\npriority: 2\n" + extra + "---\n"
	}
	writeFile(t, filepath.Join(root, "tickets", "NextBoard", "nb-epic.md"), front("nb-epic", "backlog", "epic", "")+"# Board epic\n")
	writeFile(t, filepath.Join(root, "tickets", "NextBoard", "nb-a.md"), front("nb-a", "testing", "feature", "parent: NextBoard/nb-epic\n")+"# Accept the host\n")
	writeFile(t, filepath.Join(root, "tickets", "NextBoard", "nb-b.md"),
		strings.Replace(front("nb-b", "ready", "feature", ""), "deps: []", "deps: [nb-a]", 1)+"# Install the service\n\nNeeds NextBoard/nb-a first.\n")
	writeFile(t, filepath.Join(root, "tickets", "ingress", "in-x.md"), "---\nid: in-x\nstatus: backlog\n"+
		"deps: [ingress/in-y, NextBoard/nb-a]\nlinks: [NextBoard/nb-b]\ncreated: 2026-11-28T00:00:00Z\ntype: feature\npriority: 2\n"+
		"parent: NextBoard/nb-epic\ndep-cargo:\n  NextBoard/nb-a: the host flag\n  ingress/in-y: the route\nimplementation: NextBoard\n---\n"+
		"# Host the board\n\nThe board accepts the host (NextBoard/nb-a).\n")
	writeFile(t, filepath.Join(root, "tickets", "ingress", "in-y.md"), front("in-y", "done", "feature", "")+"# Route\n")
	return root, repo
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// runRename runs `tk project rename` and returns what it printed on stdout and
// stderr.
func runRename(t *testing.T, from, to string) (string, string, error) {
	t.Helper()
	oldStdout, oldStderr := os.Stdout, os.Stderr
	outR, outW, _ := os.Pipe()
	errR, errW, _ := os.Pipe()
	os.Stdout, os.Stderr = outW, errW
	err := runProjectRename(projectRenameCmd, []string{from, to})
	outW.Close()
	errW.Close()
	os.Stdout, os.Stderr = oldStdout, oldStderr
	out, _ := io.ReadAll(outR)
	errOut, _ := io.ReadAll(errR)
	return string(out), string(errOut), err
}

// namespaceDirs is the store's namespace directories as the filesystem lists
// them: their own spelling, which a Stat on a case-insensitive filesystem does
// not tell.
func namespaceDirs(t *testing.T, root string) []string {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(root, "tickets"))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	return names
}

// storeFingerprint is every file under the central root and the local config
// directory with a hash of its content, so a refused rename can be shown to
// have changed nothing.
func storeFingerprint(t *testing.T, root string) []string {
	t.Helper()
	home, _ := os.UserHomeDir()
	var prints []string
	for _, dir := range []string{root, filepath.Join(home, ".ticket")} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			raw, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			sum := sha256.Sum256(raw)
			prints = append(prints, path+" "+hex.EncodeToString(sum[:]))
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return prints
}

func TestProjectRenameRewritesEveryQualifiedReference(t *testing.T) {
	root, repo := renameFixture(t)
	epicBefore := readFile(t, filepath.Join(root, "tickets", "NextBoard", "nb-epic.md"))
	bBefore := readFile(t, filepath.Join(root, "tickets", "NextBoard", "nb-b.md"))

	out, errOut, err := runRename(t, "NextBoard", "nextboard")
	if err != nil {
		t.Fatalf("rename: %v\n%s", err, errOut)
	}
	for _, want := range []string{
		"Renamed project NextBoard to nextboard",
		"references rewritten in 2 ticket(s)",
		"ingress/in-x (deps, links, parent, dep-cargo, implementation)",
		"nextboard/nb-a (parent)",
		"directory: tickets/NextBoard -> tickets/nextboard",
		"catalog: namespace NextBoard renamed to nextboard",
		"config: " + filepath.Join(root, "config.yaml"),
	} {
		if !contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	if got := namespaceDirs(t, root); !slices.Equal(got, []string{"ingress", "nextboard"}) {
		t.Errorf("namespace directories = %v, want [ingress nextboard]", got)
	}
	nb := filepath.Join(root, "tickets", "nextboard")
	// A ticket with no qualified reference is not written at all; one whose
	// reference is bare keeps it bare.
	if got := readFile(t, filepath.Join(nb, "nb-epic.md")); got != epicBefore {
		t.Errorf("nb-epic changed:\n%s", got)
	}
	if got := readFile(t, filepath.Join(nb, "nb-b.md")); got != bBefore {
		t.Errorf("nb-b changed, bare dep and prose included:\n%s", got)
	}
	a := readFile(t, filepath.Join(nb, "nb-a.md"))
	if !contains(a, "id: nb-a\n") || !contains(a, "parent: nextboard/nb-epic\n") || !contains(a, "# Accept the host") {
		t.Errorf("nb-a not rewritten as expected:\n%s", a)
	}
	x := readFile(t, filepath.Join(root, "tickets", "ingress", "in-x.md"))
	for _, want := range []string{
		"deps: [ingress/in-y, nextboard/nb-a]",
		"links: [nextboard/nb-b]",
		"parent: nextboard/nb-epic",
		"  nextboard/nb-a: the host flag",
		"  ingress/in-y: the route",
		"implementation: nextboard",
		"The board accepts the host (NextBoard/nb-a).",
	} {
		if !contains(x, want) {
			t.Errorf("in-x missing %q:\n%s", want, x)
		}
	}
	if strings.Count(x, "NextBoard") != 1 {
		t.Errorf("in-x should name NextBoard in its prose alone:\n%s", x)
	}

	cat := readFile(t, ticket.CatalogPath(root))
	if want := strings.Replace(renameCatalog, "  NextBoard:", "  nextboard:", 1); cat != want {
		t.Errorf("catalog =\n%s\nwant\n%s", cat, want)
	}

	cfg, err := project.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Projects["NextBoard"]; ok {
		t.Errorf("config still keys NextBoard: %+v", cfg.Projects)
	}
	p := cfg.Projects["nextboard"]
	if p.Path != repo || p.VerifyTimeout != "5m" || !slices.Equal(p.VerifyCheckouts, []string{"/clones/nextboard"}) || !project.CentralRegistered(cfg, "nextboard") || p.RegisteredAt != "2026-11-28T01:58:33Z" || !p.AutoLink {
		t.Errorf("nextboard entry = %+v, want NextBoard's carried over", p)
	}
	for _, path := range []string{filepath.Join(root, "config.yaml"), mustConfigPath(t)} {
		if raw := readFile(t, path); contains(raw, "NextBoard") || !contains(raw, "nextboard") {
			t.Errorf("%s not renamed:\n%s", path, raw)
		}
	}

	snap, err := ticket.NewMultiStore(filepath.Join(root, "tickets")).Snapshot()
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Complete {
		t.Errorf("store reads incomplete after the rename: %v", snap.Diagnostics())
	}
	var children []string
	for _, c := range snap.Children("nextboard/nb-epic") {
		children = append(children, c.ID)
	}
	sort.Strings(children)
	if !slices.Equal(children, []string{"ingress/in-x", "nextboard/nb-a"}) {
		t.Errorf("nextboard/nb-epic children = %v, want both children kept", children)
	}
	if b, ok := snap.Get("nextboard/nb-b"); !ok || b.Status != ticket.StatusReady {
		t.Errorf("nextboard/nb-b = %+v, want it read under the new namespace", b)
	}
	if a, ok := snap.Get("nextboard/nb-a"); !ok || a.Status != ticket.StatusTesting {
		t.Errorf("nextboard/nb-a = %+v, want it kept in testing", a)
	}
}

func mustConfigPath(t *testing.T) string {
	t.Helper()
	path, err := project.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// The old qualified ID resolves nowhere after the rename — not through
// --project, not through the new project's store, not through the MCP
// server's MultiStore — even where the filesystem folds case and the old
// directory path still reaches the new directory.
func TestProjectRenameOldQualifiedIDDoesNotResolve(t *testing.T) {
	root, _ := renameFixture(t)
	if _, errOut, err := runRename(t, "NextBoard", "nextboard"); err != nil {
		t.Fatalf("rename: %v\n%s", err, errOut)
	}

	selectProject(t, "NextBoard")
	if _, _, err := resolveTicketsDir(); err == nil {
		t.Error("--project NextBoard resolved after the rename")
	}

	selectProject(t, "nextboard")
	dir, name, err := resolveTicketsDir()
	if err != nil || name != "nextboard" {
		t.Fatalf("--project nextboard = (%q, %v)", name, err)
	}
	store := ticket.NewProjectFileStore(dir, name)
	if _, err := store.Get("NextBoard/nb-a"); err == nil {
		t.Error("NextBoard/nb-a resolved through the nextboard store")
	}
	for _, id := range []string{"nb-a", "nextboard/nb-a"} {
		if got, err := store.Get(id); err != nil || got.ID != "nb-a" {
			t.Errorf("Get(%s) = %v, %v; want nb-a", id, got, err)
		}
	}
	if out := captureShow(t, store, "nextboard/nb-a", false); !contains(out, "id: nb-a") {
		t.Errorf("show nextboard/nb-a:\n%s", out)
	}
	if err := showTicket(store, "NextBoard/nb-a", false); err == nil {
		t.Error("tk show NextBoard/nb-a succeeded after the rename")
	}

	ms := ticket.NewMultiStore(filepath.Join(root, "tickets"))
	if _, err := ms.Get("NextBoard/nb-a"); err == nil {
		t.Error("MultiStore resolved NextBoard/nb-a after the rename")
	}
	if got, err := ms.Get("nextboard/nb-a"); err != nil || got.ID != "nextboard/nb-a" {
		t.Errorf("MultiStore.Get(nextboard/nb-a) = %v, %v", got, err)
	}
}

func TestProjectRenameRefusesChangingNothing(t *testing.T) {
	for _, tc := range []struct {
		name, from, to, want string
		setup                func(t *testing.T, root string)
	}{
		{name: "new breaks the grammar", from: "NextBoard", to: "Next-Board", want: project.NameRule},
		{name: "new breaks the grammar with a separator", from: "NextBoard", to: "next/board", want: project.NameRule},
		{name: "new is registered", from: "NextBoard", to: "ingress", want: `"ingress" is already registered`},
		{name: "new has a store directory", from: "NextBoard", to: "board", want: `already has a store directory "board"`,
			setup: func(t *testing.T, root string) {
				writeFile(t, filepath.Join(root, "tickets", "board", "b-1.md"), "---\nid: b-1\nstatus: ready\ntype: feature\npriority: 2\n---\n# Stray\n")
			}},
		{name: "new has a store directory in another case", from: "NextBoard", to: "board", want: `already has a store directory "Board"`,
			setup: func(t *testing.T, root string) {
				if err := os.MkdirAll(filepath.Join(root, "tickets", "Board"), 0o755); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "old is not registered", from: "nope", to: "board", want: `"nope" is not a registered project`},
		{name: "old is only a directory", from: "legacy", to: "board", want: `"legacy" is not a registered project`,
			setup: func(t *testing.T, root string) {
				if err := os.MkdirAll(filepath.Join(root, "tickets", "legacy"), 0o755); err != nil {
					t.Fatal(err)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root, _ := renameFixture(t)
			if tc.setup != nil {
				tc.setup(t, root)
			}
			before := storeFingerprint(t, root)
			_, _, err := runRename(t, tc.from, tc.to)
			if err == nil || !contains(err.Error(), tc.want) {
				t.Fatalf("rename %s %s = %v, want a refusal containing %q", tc.from, tc.to, err, tc.want)
			}
			if after := storeFingerprint(t, root); !slices.Equal(before, after) {
				t.Errorf("a refused rename changed the store:\nbefore %v\nafter  %v", before, after)
			}
		})
	}
}

// A case-only rename in a git store is committed in the spelling it was given:
// git with core.ignorecase stages nothing for it from the working tree, so the
// rename records the directory move itself, and the next sync cycle commits
// the rest and the tree holds the new spelling alone.
func TestProjectRenameCaseOnlyIsCommittedInTheNewSpelling(t *testing.T) {
	root, _ := renameFixture(t)
	runGit(t, root, "init")
	runGit(t, root, "config", "user.email", "test@test.com")
	runGit(t, root, "config", "user.name", "test")
	runGit(t, root, "add", "--", "tickets/", "config.yaml", ticket.CatalogFile)
	runGit(t, root, "commit", "-m", "seed")

	out, errOut, err := runRename(t, "NextBoard", "nextboard")
	if err != nil {
		t.Fatalf("rename: %v\n%s", err, errOut)
	}
	if !contains(out, "git: directory move committed as ") {
		t.Errorf("output does not name the commit:\n%s", out)
	}

	if _, committed, msg := commitStoreTree(root, false); msg != "" || !committed {
		t.Fatalf("sync commit = (%v, %q), want the rest of the rename committed", committed, msg)
	}
	tree, err := execCommand("git", "-C", root, "ls-tree", "-r", "--name-only", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"tickets/nextboard/nb-a.md", "tickets/nextboard/nb-b.md", "tickets/nextboard/nb-epic.md"} {
		if !contains(tree, want) {
			t.Errorf("HEAD tree missing %s:\n%s", want, tree)
		}
	}
	if contains(tree, "tickets/NextBoard/") {
		t.Errorf("HEAD tree still holds the old spelling:\n%s", tree)
	}
	if status, _ := execCommand("git", "-C", root, "status", "--porcelain", "--", "tickets/", "config.yaml", ticket.CatalogFile); strings.TrimSpace(status) != "" {
		t.Errorf("store paths not clean after the sync commit:\n%s", status)
	}
	if committed := readFile(t, filepath.Join(root, "tickets", "ingress", "in-x.md")); !contains(committed, "nextboard/nb-a") {
		t.Errorf("in-x not rewritten:\n%s", committed)
	}
	show, _ := execCommand("git", "-C", root, "show", "HEAD:tickets/ingress/in-x.md")
	if !contains(show, "deps: [ingress/in-y, nextboard/nb-a]") {
		t.Errorf("the rewritten reference was not committed:\n%s", show)
	}
}

// The second machine pulls a rename made on the first and runs the same
// command: only its local config entry moves, keeping its own path.
func TestProjectRenamePickedUpOnASecondMachine(t *testing.T) {
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare")

	rootA, _ := renameFixture(t)
	homeA, _ := os.UserHomeDir()
	runGit(t, rootA, "init")
	runGit(t, rootA, "config", "user.email", "a@test.com")
	runGit(t, rootA, "config", "user.name", "a")
	runGit(t, rootA, "add", "--", "tickets/", "config.yaml", ticket.CatalogFile)
	runGit(t, rootA, "commit", "-m", "seed")
	runGit(t, rootA, "remote", "add", "origin", bare)
	runGit(t, rootA, "push", "-u", "origin", "HEAD")

	// Machine B: its own clone and its own local config, with its own checkout
	// path, verify_timeout and verify_checkouts for NextBoard.
	homeB := t.TempDir()
	rootB := filepath.Join(t.TempDir(), "store")
	if out, err := execCommand("git", "clone", bare, rootB); err != nil {
		t.Fatalf("clone: %v (%s)", err, out)
	}
	runGit(t, rootB, "config", "user.email", "b@test.com")
	runGit(t, rootB, "config", "user.name", "b")
	repoB := t.TempDir()
	writeFile(t, filepath.Join(homeB, ".ticket", "config.yaml"),
		"central_root: "+rootB+"\nprojects:\n  NextBoard:\n    path: "+repoB+"\n    verify_timeout: 9m\n    verify_checkouts: [/clones/b]\n")

	if _, errOut, err := runRename(t, "NextBoard", "nextboard"); err != nil {
		t.Fatalf("rename on A: %v\n%s", err, errOut)
	}
	if warning := syncCentralStore(context.Background(), rootA); warning != "" {
		t.Fatalf("sync on A: %s", warning)
	}

	t.Setenv("HOME", homeB)
	if warning := syncCentralStore(context.Background(), rootB); warning != "" {
		t.Fatalf("sync on B: %s", warning)
	}
	before := readFile(t, filepath.Join(rootB, "tickets", "ingress", "in-x.md"))
	out, errOut, err := runRename(t, "NextBoard", "nextboard")
	if err != nil {
		t.Fatalf("rename on B: %v\n%s", err, errOut)
	}
	if !contains(out, "Picked up the rename of NextBoard to nextboard made on another machine") {
		t.Errorf("output on B:\n%s", out)
	}
	if contains(out, "references rewritten") {
		t.Errorf("the pickup rewrote tickets:\n%s", out)
	}
	if got := readFile(t, filepath.Join(rootB, "tickets", "ingress", "in-x.md")); got != before {
		t.Errorf("the pickup changed in-x:\n%s", got)
	}
	if got := namespaceDirs(t, rootB); !slices.Equal(got, []string{"ingress", "nextboard"}) {
		t.Errorf("B's namespace directories = %v", got)
	}
	cfg, err := project.Load()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := cfg.Projects["NextBoard"]; ok {
		t.Errorf("B's config still keys NextBoard: %+v", cfg.Projects)
	}
	if p := cfg.Projects["nextboard"]; p.Path != repoB || p.VerifyTimeout != "9m" || !slices.Equal(p.VerifyCheckouts, []string{"/clones/b"}) || !project.CentralRegistered(cfg, "nextboard") {
		t.Errorf("B's nextboard entry = %+v, want B's own path, timeout and checkouts, registered", p)
	}
	if name, source := project.ResolveName(cfg, repoB, ""); name != "nextboard" || source != project.SourceConfig {
		t.Errorf("B's checkout resolves to (%q, %q), want nextboard from config", name, source)
	}
	if status, _ := execCommand("git", "-C", rootB, "status", "--porcelain"); strings.TrimSpace(status) != "" {
		t.Errorf("the pickup left B's store dirty:\n%s", status)
	}

	// Once picked up, the same command is an ordinary rename of a project
	// that is no longer registered, and refuses.
	if _, _, err := runRename(t, "NextBoard", "nextboard"); err == nil || !contains(err.Error(), `"NextBoard" is not a registered project`) {
		t.Errorf("a second pickup = %v, want it refused", err)
	}
	t.Setenv("HOME", homeA)
	if _, _, err := runRename(t, "NextBoard", "nextboard"); err == nil || !contains(err.Error(), `"NextBoard" is not a registered project`) {
		t.Errorf("re-running the rename on A = %v, want it refused", err)
	}
}

// A pull that leaves the directory in its old spelling, as a case-insensitive
// filesystem can, is respelled by the pickup.
func TestProjectRenamePickupRespellsTheDirectory(t *testing.T) {
	root, repo := renameFixture(t)
	// The shared half as the first machine left it; the local half and the
	// directory as this machine still has them.
	cfg, err := project.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Projects["nextboard"] = project.ProjectConfig{Store: "central", AutoLink: true, AutoClose: true}
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}
	shared := readFile(t, filepath.Join(root, "config.yaml"))
	shared = strings.Replace(shared, "    NextBoard:\n        store: central\n        auto_link: true\n        auto_close: true\n        registered_at: \"2026-11-28T01:58:33Z\"\n", "", 1)
	writeFile(t, filepath.Join(root, "config.yaml"), shared)
	writeFile(t, ticket.CatalogPath(root), strings.Replace(renameCatalog, "  NextBoard:", "  nextboard:", 1))
	if contains(shared, "NextBoard") {
		t.Fatalf("fixture: shared config still registers NextBoard:\n%s", shared)
	}

	out, errOut, err := runRename(t, "NextBoard", "nextboard")
	if err != nil {
		t.Fatalf("pickup: %v\n%s", err, errOut)
	}
	if !contains(out, "Picked up") || !contains(out, "directory: tickets/NextBoard -> tickets/nextboard") {
		t.Errorf("output:\n%s", out)
	}
	if got := namespaceDirs(t, root); !slices.Equal(got, []string{"ingress", "nextboard"}) {
		t.Errorf("namespace directories = %v", got)
	}
	cfg, err = project.Load()
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.Projects["nextboard"]; p.Path != repo || p.VerifyTimeout != "5m" {
		t.Errorf("nextboard entry = %+v", p)
	}
}

// Short of the whole rename having landed in the shared store, a registered
// new is refused as it always is.
func TestProjectRenamePickupRefusesAPartialRename(t *testing.T) {
	root, _ := renameFixture(t)
	cfg, err := project.Load()
	if err != nil {
		t.Fatal(err)
	}
	// The shared config registers nextboard and not NextBoard, but no
	// nextboard directory has arrived, and the catalog still names NextBoard.
	cfg.Projects["nextboard"] = project.ProjectConfig{Store: "central"}
	p := cfg.Projects["NextBoard"]
	p.Store = ""
	cfg.Projects["NextBoard"] = p
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}
	before := storeFingerprint(t, root)
	if _, _, err := runRename(t, "NextBoard", "nextboard"); err == nil || !contains(err.Error(), "still has the namespace \"NextBoard\"") {
		t.Errorf("pickup with the catalog unrenamed = %v, want it refused", err)
	}
	if after := storeFingerprint(t, root); !slices.Equal(before, after) {
		t.Errorf("a refused pickup changed the store")
	}
	writeFile(t, ticket.CatalogPath(root), strings.Replace(renameCatalog, "  NextBoard:\n    kind: project\n", "", 1))
	if err := os.Rename(filepath.Join(root, "tickets", "NextBoard"), filepath.Join(root, "tickets", "other")); err != nil {
		t.Fatal(err)
	}
	before = storeFingerprint(t, root)
	if _, _, err := runRename(t, "NextBoard", "nextboard"); err == nil || !contains(err.Error(), "run `tk sync` to pull the rename") {
		t.Errorf("pickup with no nextboard directory = %v, want it refused", err)
	}
	if after := storeFingerprint(t, root); !slices.Equal(before, after) {
		t.Errorf("a refused pickup changed the store")
	}
}
