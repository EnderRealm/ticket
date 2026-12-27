package ticket

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Live is one central store's graph held across reads, for a long-running
// server whose clients should all see one reading rather than each building
// its own.
//
// Every read revalidates: it stats exactly what a snapshot reads and returns
// the graph it already holds when nothing changed, without the store lock, so
// reads of an unchanged store never hold up a writer. When anything did change
// it rebuilds under the shared store lock, one reader at a time. Writers
// outside this process — `tk serve`, the CLI, the commit watcher, a hand edit
// — keep writing the markdown directly, and the next read sees them without
// being told.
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
	timedOutAt  time.Time // when a read last gave up on the store lock
	timeoutErr  error     // and what it returned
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
// unchanged since it was built, otherwise a fresh one. Concurrent reads in this
// process take turns, so they have at most one shared hold on the store lock
// between them, and one that queued behind a rebuild reuses its graph.
//
// The first check needs no store lock. A write changes the stat of every file
// it touches, so a scan that matches the held fingerprint found each file as
// the held graph read it, and the held graph was the store's state when the
// scan began. A write that finished before the read is therefore always seen,
// and one still in progress is either seen, and waited for under the lock, or
// ordered after this read.
//
// The fingerprint cached is the one taken under the lock and before the rebuild
// reads, so a file written by a writer that does not take the store lock
// between the two is seen as a change on the next read rather than cached under
// the newer fingerprint.
//
// A read that has to wait for the store lock keeps the others queued behind it.
// If it times out, those already queued fail with it rather than each waiting
// storeLockTimeout in turn.
func (l *Live) Snapshot() (*Snapshot, error) {
	queuedAt := time.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	fingerprint, err := l.c.fingerprint()
	if err != nil {
		return nil, err
	}
	if l.snap != nil && fingerprint == l.fingerprint {
		return l.snap, nil
	}
	if queuedAt.Before(l.timedOutAt) {
		return nil, l.timeoutErr
	}

	path, err := l.c.lockPath()
	if err != nil {
		return nil, err
	}
	release, err := acquireStoreLock(path, false)
	if err != nil {
		if errors.Is(err, ErrStoreLockTimeout) {
			l.timedOutAt, l.timeoutErr = time.Now(), err
		}
		return nil, err
	}
	defer release()
	fingerprint, err = l.c.fingerprint()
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
