package ticket

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/EnderRealm/ticket/v7/internal/project"
)

// CentralStoreForRepo resolves a repo directory to the project store it owns in
// the central store: the store, whether that project is unregistered, and
// whether anything resolved at all. Reads ~/.ticket/config.yaml plus the shared
// <central_root>/config.yaml, resolves the project name via explicit path
// mapping, git remote, or directory basename, and returns a FileStore rooted at
// <central_root>/tickets/<name>.
//
// This is the choke point for "where do this repo's tickets live" — the CLI's
// own resolution and `tk move`'s destination both read through it, so a move
// cannot land tickets somewhere the repo's own `tk ls` will never look.
//
// The returned FileStore may wrap a directory that does not yet exist: a
// registered project that has never held a ticket arrives without one from a
// fresh clone of the central store, and List() on a missing directory returns
// (nil, nil) so callers can treat that as an empty project.
func CentralStoreForRepo(repoDir string) (store *FileStore, unregistered, ok bool) {
	cfg, err := project.Load()
	if err != nil {
		return nil, false, false
	}
	name, _ := project.ResolveName(cfg, repoDir, "")
	// ValidName, not merely non-empty: the config-path source of ResolveName
	// returns the config map key verbatim, and filepath.Join cleans traversal
	// segments rather than failing, so a crafted key would resolve a store
	// outside the central root — and this resolution feeds writes, not just
	// reads. MultiStore.storeFor guards the identical name-into-path join.
	if !project.ValidName(name) {
		return nil, false, false
	}
	dir, err := project.CentralProjectDir(name)
	if err != nil {
		return nil, false, false
	}
	if project.CentralRegistered(cfg, name) {
		return NewProjectFileStore(dir, name), false, true
	}
	// An unregistered project can still hold tickets centrally — written before
	// MultiStore.Create started refusing them, or replicated from another
	// machine. Falling through would resolve to a local store and report an
	// empty list while the tickets sit on disk. Surfacing them is read-only:
	// registering the project is `tk init`'s job, so the caller warns rather
	// than writing config.
	//
	// Lstat, not Stat: this resolution feeds writes as well as reads, so
	// following a symlink here would land a `tk create` outside the store —
	// exactly what MultiStore.Create refuses — and the listing walk does not
	// follow it either.
	if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
		return nil, false, false
	}
	// The name that got here is a guess — a git remote or a directory basename —
	// so it can collide with an unrelated project's central dir. A repo holding
	// its own .tickets/ keeps it, which also leaves a project deliberately
	// registered with a non-central store on the store it actually has.
	if _, found := FindTicketsDir(repoDir); found {
		return nil, false, false
	}
	return NewProjectFileStore(dir, name), true, true
}

// ResolveStoreForRepo opens the store a repo's tickets live in, in the order
// that repo's own tk resolves them: its project directory in the central store,
// then a .tickets/ the repo owns. A repo that resolves to neither is an error
// naming it — the alternative, joining ".tickets" onto the path and letting the
// write create it, mints a store nothing else reads and orphans whatever lands
// there.
func ResolveStoreForRepo(repoDir string) (*FileStore, error) {
	abs, err := filepath.Abs(repoDir)
	if err != nil {
		return nil, fmt.Errorf("invalid repo path %s: %w", repoDir, err)
	}
	if store, _, ok := CentralStoreForRepo(abs); ok {
		return store, nil
	}
	if dir, ok := FindTicketsDir(abs); ok {
		return NewFileStore(dir), nil
	}
	return nil, fmt.Errorf("no ticket store found for %s — run `tk init` there to register the project", abs)
}
