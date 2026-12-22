package ticket

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
)

// Live is one central store's graph held across reads, for a long-running
// server whose clients should all see one reading rather than each building
// its own.
//
// Every read revalidates: it takes the shared store lock, stats exactly what a
// snapshot reads, and returns the graph it already holds when nothing changed,
// rebuilding under the same hold when anything did. Writers outside this
// process — `tk serve`, the CLI, the commit watcher, a hand edit — keep writing
// the markdown directly, and the next read sees them without being told.
//
// Writes do not go through Live. They go through Store() and the existing
// entry points (Mutate, ApplyAction, ClaimTicket, SaveEdit, Create, Delete),
// which take the exclusive store lock and judge their preconditions against a
// snapshot read under it, so there is one write path and one set of rules.
//
// The snapshot a read returns is shared with every other reader until the
// store changes: callers must treat it, and every ticket in it, as read-only.
type Live struct {
	store *MultiStore
	c     *central

	// OnBuild, when set, is called after every build with the graph just
	// built, under Live's lock. Set it before the first read.
	OnBuild func(snap *Snapshot)

	mu          sync.Mutex
	snap        *Snapshot
	fingerprint string
	builds      int
}

// NewLive returns a Live over the central store m is rooted in. Nothing is
// read until the first Snapshot.
func NewLive(m *MultiStore) *Live {
	l := &Live{c: centralForMulti(m)}
	view := *m
	view.live = l
	l.store = &view
	return l
}

// Store is the store writes go through. Its Snapshot, List and ListWithSkips
// read this Live's graph, so a consumer reading and writing through it — the
// MCP tools `tk server` reaches — reads the one shared graph rather than
// building its own. Get still reads the ticket's file.
func (l *Live) Store() *MultiStore {
	return l.store
}

// Builds is how many times the graph has been read from disk, so reuse
// between changes can be observed.
func (l *Live) Builds() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.builds
}

// Snapshot returns the current graph: the one already held when the store is
// unchanged since it was built, otherwise a fresh one. The fingerprint is
// taken before the rebuild reads, so a file written by a writer that does not
// take the store lock between the two is seen as a change on the next read
// rather than cached under the newer fingerprint. Concurrent reads in this
// process share one check and at most one rebuild.
func (l *Live) Snapshot() (*Snapshot, error) {
	path, err := l.c.lockPath()
	if err != nil {
		return nil, err
	}
	release, err := acquireStoreLock(path, false)
	if err != nil {
		return nil, err
	}
	defer release()

	l.mu.Lock()
	defer l.mu.Unlock()
	fingerprint, err := l.c.fingerprint()
	if err != nil {
		return nil, err
	}
	if l.snap != nil && fingerprint == l.fingerprint {
		return l.snap, nil
	}
	snap, err := l.c.snapshotLocked()
	if err != nil {
		return nil, err
	}
	l.snap, l.fingerprint = snap, fingerprint
	l.builds++
	if l.OnBuild != nil {
		l.OnBuild(snap)
	}
	return snap, nil
}

// fingerprint is a stat-only digest of everything readSources reads for a
// central store: the catalog, the entries of the tickets directory, and every
// `.md` file in each namespace directory by name, size, mode, modification
// time and inode. The inode is there because every tk write replaces a file
// by rename, which changes it even when the size and the clock's reading do
// not. Errors that readSources turns into skips — a namespace that cannot be
// listed, a file that vanished between the listing and its stat — are folded
// into the digest rather than returned, so the snapshot built off them is the
// one that reports them.
func (c *central) fingerprint() (string, error) {
	h := sha256.New()
	stamp := func(label string, info fs.FileInfo) {
		var ino uint64
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			ino = uint64(st.Ino)
		}
		fmt.Fprintf(h, "%s\x00%d\x00%v\x00%d\x00%d\n", label, info.Size(), info.Mode(), info.ModTime().UnixNano(), ino)
	}

	if info, err := os.Stat(CatalogPath(c.root)); err != nil {
		fmt.Fprintf(h, "catalog\x00%s\n", oneLine(err))
	} else {
		stamp("catalog", info)
	}

	entries, err := os.ReadDir(c.ticketsDir)
	if err != nil && !os.IsNotExist(err) {
		return "", err
	}
	for _, e := range entries {
		fmt.Fprintf(h, "entry\x00%s\x00%v\n", e.Name(), e.Type())
		if !e.IsDir() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(c.ticketsDir, e.Name()))
		if err != nil {
			fmt.Fprintf(h, "list\x00%s\x00%s\n", e.Name(), oneLine(err))
			continue
		}
		for _, f := range files {
			if !strings.HasSuffix(f.Name(), ".md") {
				continue
			}
			label := e.Name() + "/" + f.Name()
			info, err := f.Info()
			if err != nil {
				fmt.Fprintf(h, "file\x00%s\x00%s\n", label, oneLine(err))
				continue
			}
			stamp(label, info)
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}
