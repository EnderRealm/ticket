package ticket

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// lstatProjectDir reports whether the project directory name under root may be
// written to, and whether it is missing.
//
// Lstat, not Stat: the central store is a git repo and git tracks symlinks, so a
// project directory can arrive as one from another committer. A write through it
// lands at its target, outside the store, and MultiStore.projects() does not
// follow it either, so the tickets would be unlistable.
//
// A missing directory is not an error but a state the caller decides on: git
// tracks no empty directories, so a registered project that has never held a
// ticket arrives from a fresh clone of the central store without one.
//
// A directory that answers the Lstat under another spelling is refused: APFS
// folds case by default, so after `tk project rename NextBoard nextboard` the
// path tickets/NextBoard still reaches tickets/nextboard, and a read through it
// would resolve the old namespace's IDs to the new one's tickets. The name has
// to be the directory's own entry name, which is what the listing reads.
//
// This is the one definition MultiStore.Create and CentralStoreForRepo both
// call, and the two refusal messages live only here. Both write paths carried
// their own copy of the check, and a branch of one of them was missed — see
// ticket d845 — so a write by repo was refused where the identical write by
// project name was not.
func lstatProjectDir(root, name string) (missing bool, err error) {
	info, err := os.Lstat(filepath.Join(root, name))
	switch {
	case err == nil && !info.IsDir():
		return false, fmt.Errorf("project %q in %s is not a directory — refusing to write outside the store", name, root)
	case err != nil && !os.IsNotExist(err):
		return false, fmt.Errorf("project %q in %s: %w", name, root, err)
	case err != nil:
		return true, nil
	}
	spelled, err := entryNamed(root, name)
	if err != nil {
		return false, fmt.Errorf("project %q in %s: %w", name, root, err)
	}
	if spelled != name {
		return false, fmt.Errorf("project %q in %s reaches a directory listed under another spelling (%q): this filesystem does not tell the names apart, and %q is not a namespace of this store", name, root, spelled, name)
	}
	return false, nil
}

// entryNamed returns the entry of dir that name reaches: name itself when dir
// lists it, otherwise the entry that differs from it only in case, or "" when
// neither is listed.
func entryNamed(dir, name string) (string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	folded := ""
	for _, e := range entries {
		if e.Name() == name {
			return name, nil
		}
		if folded == "" && strings.EqualFold(e.Name(), name) {
			folded = e.Name()
		}
	}
	return folded, nil
}
