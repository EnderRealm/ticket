package ticket

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Each change readSources would see rebuilds the graph exactly once, and a
// read with no change between hands back the graph already held.
func TestLiveRebuildsOnEveryChangeASnapshotReads(t *testing.T) {
	root, ms := centralFixture(t, true)
	mustCreate(t, ms,
		mkEpic("_root/idea-0001", StatusBacklog, ""),
		mkWithParent("warp/w-0002", StatusReady, "_root/idea-0001"),
	)
	live := NewLive(ms)
	read := func() *Snapshot {
		t.Helper()
		snap, err := live.Snapshot()
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}
	first := read()
	if again := read(); again != first || live.Builds() != 1 {
		t.Fatalf("unchanged store: builds %d, same graph %t", live.Builds(), again == first)
	}

	path := filepath.Join(root, "tickets", "warp", "w-0002.md")
	changes := []struct {
		name   string
		change func(t *testing.T)
		check  func(t *testing.T, snap *Snapshot)
	}{
		{
			// No ticket file moves; the catalog alone decides the foreign child.
			name: "catalog drops cross-project parents",
			change: func(t *testing.T) {
				writeCatalog(t, root, "required_features: [root-namespace]\nnamespaces:\n  _root: {kind: root}\n  warp: {kind: project}\n  loom: {kind: project}\n  ticket: {kind: project}\n")
			},
			check: func(t *testing.T, snap *Snapshot) {
				if n := len(snap.Children("_root/idea-0001")); n != 0 {
					t.Errorf("Root epic has %d children after the catalog stopped allowing foreign ones", n)
				}
			},
		},
		{
			// Same size, mtime put back: only the inode the rename gave it moved.
			name: "rewrite by rename with size and mtime preserved",
			change: func(t *testing.T) {
				info, err := os.Stat(path)
				if err != nil {
					t.Fatal(err)
				}
				data, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				data = []byte(string(data[:len(data)-1]) + "x")
				tmp := path + ".tmp"
				if err := os.WriteFile(tmp, data, 0o644); err != nil {
					t.Fatal(err)
				}
				if err := os.Chtimes(tmp, info.ModTime(), info.ModTime()); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(tmp, path); err != nil {
					t.Fatal(err)
				}
			},
			check: func(t *testing.T, snap *Snapshot) {
				w, _ := snap.Get("warp/w-0002")
				if !strings.Contains(w.Body, "x") {
					t.Errorf("body = %q, want the rewritten byte", w.Body)
				}
			},
		},
		{
			name: "file made unreadable",
			change: func(t *testing.T) {
				if os.Geteuid() == 0 {
					t.Skip("root reads every file")
				}
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(path, 0o644) })
			},
			check: func(t *testing.T, snap *Snapshot) {
				if snap.Complete {
					t.Error("snapshot complete with a ticket file it cannot read")
				}
			},
		},
	}
	prev := first
	for _, c := range changes {
		builds := live.Builds()
		c.change(t)
		snap := read()
		if snap == prev || live.Builds() != builds+1 {
			t.Errorf("%s: builds %d → %d, new graph %t; want one rebuild", c.name, builds, live.Builds(), snap != prev)
			continue
		}
		if read() != snap || live.Builds() != builds+1 {
			t.Errorf("%s: a second read rebuilt again", c.name)
		}
		c.check(t, snap)
		prev = snap
	}
}
