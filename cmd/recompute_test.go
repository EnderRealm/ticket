package cmd

import (
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"testing"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/journal"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// A rebuild has to key entries exactly as the watch cycle does. Both write the
// same file, so a recompute that kept the namespaced form would split one
// ticket's history across two keys and hide the recomputed half from every
// reader that queries by bare ID.
func TestRecomputeKeysNamespacedRefToBareID(t *testing.T) {
	home := setupTestHome(t)

	repo := filepath.Join(home, "rc-proj")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	runGit(t, repo, "init")
	runGit(t, repo, "config", "user.email", "test@test.com")
	runGit(t, repo, "config", "user.name", "test")

	cfg := project.Config{
		CentralRoot: filepath.Join(home, "central"),
		Projects: map[string]project.ProjectConfig{
			"rc-proj": {Path: repo, Store: "central", AutoLink: true, AutoClose: true},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("work\n"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	runGit(t, repo, "add", "-A")
	runGit(t, repo, "commit", "-m", "[rc-proj/rc-1234] Namespaced ref")

	recomputeProject = "rc-proj"
	t.Cleanup(func() { recomputeProject = "" })

	if err := runRecompute(recomputeCmd, nil); err != nil {
		t.Fatalf("runRecompute: %v", err)
	}

	entries, err := journal.ReadEntries("rc-proj")
	if err != nil {
		t.Fatalf("ReadEntries: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("journal has %d entries, want 1: %+v", len(entries), entries)
	}
	if entries[0].Ticket != "rc-1234" {
		t.Errorf("entry ticket = %q, want the bare %q", entries[0].Ticket, "rc-1234")
	}
}

// A rebuild walks the history the watch cycle lands from. A recompute run
// while a closing commit is still local leaves it out of the journal, so once
// it is pushed the next cycle lands the ticket, once, rather than skipping a
// commit the journal already knows.
func TestRecomputeLeavesUnpushedCommitToLand(t *testing.T) {
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare", "-q")
	repo := checkout(t, "proj")
	runGit(t, repo, "remote", "add", "origin", bare)
	runGit(t, repo, "push", "-q", "-u", "origin", "HEAD")
	storeRoot := t.TempDir()
	maintainedStudio(t, storeRoot, repo, "1h")
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	store := ticket.NewProjectFileStore(filepath.Join(storeRoot, "tickets", "proj"), "proj")
	mkCentral(t, store, "recomputed-0001", ticket.TypeFeature, ticket.StatusReady, "")
	commitClosing(t, repo, "recomputed-0001")

	recomputeProject = "proj"
	t.Cleanup(func() { recomputeProject = "" })
	if err := runRecompute(recomputeCmd, nil); err != nil {
		t.Fatalf("runRecompute: %v", err)
	}
	if entries, _ := journal.ReadEntries("proj"); len(entries) != 0 {
		t.Fatalf("recompute journalled an unpushed commit: %+v", entries)
	}

	runGit(t, repo, "push", "-q")
	m, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.release)
	m.tick(context.Background())
	m.tick(context.Background())

	tk, err := store.Get("recomputed-0001")
	if err != nil {
		t.Fatal(err)
	}
	if tk.Status != ticket.StatusDone || landingNotes(tk) != 1 {
		t.Errorf("recomputed-0001: status %s with %d landing notes, want done with one", tk.Status, landingNotes(tk))
	}
	if entries, _ := journal.ReadEntries("proj"); len(entries) != 1 {
		t.Errorf("journal = %+v, want the pushed commit once", entries)
	}
}

// Recompute does not fetch. A closing commit another checkout pushed since the
// last fetch is left out of the rebuilt journal, so the next cycle fetches it,
// journals it and lands the ticket, once, rather than skipping a commit
// recompute had already recorded.
func TestRecomputeLeavesUnfetchedCommitToLand(t *testing.T) {
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare", "-q")
	repo := checkout(t, "proj")
	runGit(t, repo, "remote", "add", "origin", bare)
	runGit(t, repo, "push", "-q", "-u", "origin", "HEAD")
	other := t.TempDir()
	runGit(t, other, "clone", "-q", bare, ".")
	runGit(t, other, "config", "user.email", "other@test.com")
	runGit(t, other, "config", "user.name", "other")
	storeRoot := t.TempDir()
	maintainedStudio(t, storeRoot, repo, "1h")
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	store := ticket.NewProjectFileStore(filepath.Join(storeRoot, "tickets", "proj"), "proj")
	mkCentral(t, store, "fetched-0001", ticket.TypeFeature, ticket.StatusReady, "")
	commitClosing(t, other, "fetched-0001")
	runGit(t, other, "push", "-q")

	recomputeProject = "proj"
	t.Cleanup(func() { recomputeProject = "" })
	if err := runRecompute(recomputeCmd, nil); err != nil {
		t.Fatalf("runRecompute: %v", err)
	}
	if entries, _ := journal.ReadEntries("proj"); len(entries) != 0 {
		t.Fatalf("recompute journalled a commit it fetched: %+v", entries)
	}

	m, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.release)
	m.tick(context.Background())
	m.tick(context.Background())

	tk, err := store.Get("fetched-0001")
	if err != nil {
		t.Fatal(err)
	}
	if tk.Status != ticket.StatusDone || landingNotes(tk) != 1 {
		t.Errorf("fetched-0001: status %s with %d landing notes, want done with one", tk.Status, landingNotes(tk))
	}
	if entries, _ := journal.ReadEntries("proj"); len(entries) != 1 {
		t.Errorf("journal = %+v, want the pushed commit once", entries)
	}
}
