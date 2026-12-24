package ticket

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// ErrConflict reports a write refused because the ticket's file changed between
// the read the caller modified and the write it attempted. It is the outcome a
// caller can act on — re-read the ticket and apply the change again — and it
// exists so that a losing writer never silently discards the winner's work.
// Match it with errors.Is; every path that surfaces it wraps it with the ticket
// ID.
var ErrConflict = errors.New("ticket changed on disk since it was read")

// versionOf identifies a ticket file by its bytes. Update compares the version
// a ticket was read at against the file's current one, so a write only lands on
// the state it was computed from.
func versionOf(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// lockTicket takes the exclusive advisory lock covering one ticket and returns
// the function that releases it. It blocks until the lock is free.
//
// Per ticket, not per store: writers to different tickets touch different files
// and have nothing to serialise, so one lock over the store would put every
// unrelated write behind whichever one holds it.
//
// The scope is one machine. flock coordinates the tk processes on a host — a
// `tk serve` per agent, a CLI run beside them — which is where overlapping
// writes come from. A store shared between machines is exchanged by git
// commits, not by concurrent access to one directory, and flock over a network
// filesystem does not reliably lock at all.
func (s *FileStore) lockTicket(id string) (func(), error) {
	path, err := s.lockFile(id)
	if err != nil {
		return nil, err
	}
	for {
		f, err := openLockFile(path)
		if err != nil {
			return nil, fmt.Errorf("lock %s: %w", id, err)
		}
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", id, err)
		}
		// The sweep may have removed the file while this call waited on it, and a
		// writer arriving since then locks the file the path names now.
		current, err := isCurrentLockFile(f, path)
		if err != nil {
			f.Close()
			return nil, fmt.Errorf("lock %s: %w", id, err)
		}
		if current {
			// Closing releases the lock: an flock belongs to the open file
			// description, and this descriptor is the only one holding it.
			return func() { f.Close() }, nil
		}
		f.Close()
	}
}

// openLockFile opens a lock file, creating it if it is not there.
func openLockFile(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_CREATE|os.O_RDONLY|syscall.O_NOFOLLOW, 0o600)
}

// isCurrentLockFile reports whether f, just flocked, is still the file the
// path names. The sweep unlinks a lock file only while holding its flock, so
// a process granted the flock after that holds it on a file no later opener
// will see, and has to reopen and lock again; checking after the flock is
// granted is what makes that race safe.
func isCurrentLockFile(f *os.File, path string) (bool, error) {
	held, err := f.Stat()
	if err != nil {
		return false, err
	}
	named, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return os.SameFile(held, named), nil
}

// lockFile is the path of the lock file guarding one ticket, creating the
// directory that holds it.
//
// The lock cannot be the ticket file itself: writeTicket replaces that file by
// rename, so two writers would end up holding flocks on two different inodes
// and would exclude nothing. A lock file is removed only by the sweep, under
// its flock, and every locker checks after taking the flock that it holds the
// file the path still names (isCurrentLockFile), so every holder is on the
// same inode.
//
// It lives outside the ticket store because `tk sync` stages tickets/ wholesale
// (centralStorePaths in cmd/sync.go): a lock file under the store directory
// would be committed and shipped to every other machine. It lives under the
// user's cache directory rather than in os.TempDir because no other local user
// should be able to reach it. A world-writable /tmp, which is what a Linux host
// has, lets another user pre-create the directory tk would have made: MkdirAll
// returns nil for a path that already exists whoever owns it, and from there
// they could hold the flock that blocks every writer, unlink lock files so two
// writers land on different inodes, or plant a symlink for tk's O_CREATE to
// follow. The cache directory comes from the environment — XDG_CACHE_HOME on
// Linux, which `tk serve` inherits from its MCP client — so it can name a
// shared directory too, and nothing about it is taken on trust: locksDir
// refuses a locks directory that is a symlink or is owned by another uid, and
// the lock open carries O_NOFOLLOW, so a symlink planted in the directory is
// refused rather than followed. A directory tk creates is 0700; the mode of
// one that already exists is not checked, since only its owner can have
// widened it.
//
// Like the journal, it stays under HOME and is not moved by TK_STORE_ROOT: the
// override relocates the store, and locks are about the processes on this
// machine rather than about the store's contents.
//
// One flat directory, with the canonicalized store directory hashed into each
// file's name so two stores on a host do not share a lock. A truncated hash is
// enough: a collision would need two stores agreeing on 48 bits and holding the
// same ticket ID, and it would over-serialise rather than under-serialise. The
// ticket ID stays legible in the name so the directory can be read while
// debugging a stuck writer.
//
// A deleted ticket or a removed store leaves its lock files behind, and every
// throwaway store a test builds adds its own; sweepLocks removes a ticket's
// once it is a day old, and keeps a store's for now (sweepLockEntry). A
// cleaner other than the sweep unlinking a lock file between two processes'
// opens would still leave them on different inodes until one of them next
// locks.
func (s *FileStore) lockFile(id string) (string, error) {
	if id == "" || id != filepath.Base(id) {
		return "", fmt.Errorf("invalid ticket ID %q in %s: %s", id, s.Dir, bareNameHint)
	}
	dir, err := storeDir(s)
	if err != nil {
		return "", err
	}
	locks, err := locksDir()
	if err != nil {
		return "", err
	}
	key := sha256.Sum256([]byte(dir))
	return filepath.Join(locks, hex.EncodeToString(key[:6])+"-"+id+".lock"), nil
}

// locksDir is the directory every lock file lives in — the per-ticket ones
// and the store lock (central.lockPath) alike — created on first use, and
// checked on every use: Lstat, so a symlink to a directory someone else
// controls is refused, and the owner compared against the current uid, since
// MkdirAll accepts a directory that already exists whoever owns it. Only the
// last element is checked; the components above it are the user's cache
// directory, which the environment names.
//
// A hard failure, not a fallback to a shared directory: an environment with
// neither XDG_CACHE_HOME nor HOME is a misconfiguration the caller can fix,
// and falling back to os.TempDir would restore exactly the exposure lockFile
// describes — silently, on the one platform where it matters.
func locksDir() (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate the ticket lock directory: %w", err)
	}
	locks := filepath.Join(cache, "tk", "locks")
	if err := os.MkdirAll(locks, 0o700); err != nil {
		return "", err
	}
	info, err := os.Lstat(locks)
	if err != nil {
		return "", err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !info.IsDir() || !ok || int(stat.Uid) != os.Getuid() {
		return "", fmt.Errorf("ticket lock directory %s is not a directory owned by the current user — refusing to lock through it", locks)
	}
	startLockSweep(locks)
	return locks, nil
}

const (
	// lockSweepInterval is how often the locks directory is swept, across every
	// process on the machine.
	lockSweepInterval = time.Hour
	// lockSweepAge is how old a lock file has to be before the sweep removes
	// it. A lock file is never written, so its modification time is when it was
	// created: the sweep removes the ticket locks of live stores as well as gone
	// ones, and a live store's is recreated on its next use. Store locks are
	// kept however old (sweepLockEntry).
	lockSweepAge = 24 * time.Hour
	// lockSweepLease is how long a claimed sweep that has not finished keeps
	// other processes from sweeping. A short-lived CLI that claims the sweep
	// can exit before it finishes, so the claim must not hold for a whole
	// interval; only a finished sweep does.
	lockSweepLease = 5 * time.Minute
	// lockSweepBatch is how many directory entries the sweep reads at a time,
	// so a sweep over a directory of tens of thousands of files removes some
	// before a short-lived process that started it exits.
	lockSweepBatch = 512
	// lockSweepMarker is the file in the locks directory whose modification
	// time is the last finished sweep's start, or a claimed sweep's start less
	// lockSweepInterval plus lockSweepLease.
	lockSweepMarker = ".sweep"
)

// lockSweeps holds the locks directories this process is sweeping, so it
// never runs two sweeps of one directory at once.
var lockSweeps sync.Map

// startLockSweep sweeps the locks directory in the background whenever no
// process has swept it for lockSweepInterval, so a long-lived process sweeps
// again each interval; the first sweep over a directory that has accumulated
// tens of thousands of files must not delay the call that triggers it. The
// per-call cost while a sweep is not due is one stat of the marker.
func startLockSweep(locks string) {
	if _, running := lockSweeps.LoadOrStore(locks, true); running {
		return
	}
	started := time.Now()
	if !claimLockSweep(locks) {
		lockSweeps.Delete(locks)
		return
	}
	go func() {
		defer lockSweeps.Delete(locks)
		if sweepLocks(locks) {
			os.Chtimes(filepath.Join(locks, lockSweepMarker), started, started)
		}
	}()
}

// claimLockSweep reports whether this process should sweep, setting the
// marker first so the processes starting after it do not for lockSweepLease;
// the sweep extends that to lockSweepInterval once it finishes. Two that check
// at once may both sweep, which is safe.
func claimLockSweep(locks string) bool {
	marker := filepath.Join(locks, lockSweepMarker)
	if info, err := os.Lstat(marker); err == nil && time.Since(info.ModTime()) < lockSweepInterval {
		return false
	}
	f, err := os.OpenFile(marker, os.O_CREATE|os.O_WRONLY|syscall.O_NOFOLLOW, 0o600)
	if err != nil {
		return false
	}
	f.Close()
	leased := time.Now().Add(lockSweepLease - lockSweepInterval)
	return os.Chtimes(marker, leased, leased) == nil
}

// sweepLocks removes the ticket lock files older than lockSweepAge that no
// process holds, and the store lock holder records of processes that have
// exited, and reports whether it read the whole directory; it keeps every
// store lock file (sweepLockEntry). Best effort: a file it cannot judge is
// left for the next sweep.
func sweepLocks(locks string) bool {
	dir, err := os.Open(locks)
	if err != nil {
		return false
	}
	defer dir.Close()
	for {
		entries, err := dir.ReadDir(lockSweepBatch)
		for _, e := range entries {
			sweepLockEntry(locks, e)
		}
		if errors.Is(err, io.EOF) {
			return true
		}
		if err != nil {
			return false
		}
	}
}

// sweepLockEntry removes one entry of the locks directory if sweepLocks
// should.
//
// A store lock is kept however old. A process whose locking predates the
// sweep (b3928cd) — a long-lived `tk serve`, or shuttle while it links an
// older pkg/ticket — keeps one descriptor on each store lock it has used and
// never checks it against the path (isCurrentLockFile). Were the file
// removed, that process would go on locking the removed inode while every
// newer one locks the file the path names, and the store-wide snapshot and
// validation that central.write runs under the lock would exclude nothing
// between them. The sweep cannot see such a descriptor: it holds no flock
// while idle and writes no holder record, and nothing about the store, not
// even its directory being gone, says that no such process still runs. So
// store lock files accumulate, one per store ever opened, until removal
// returns under ticket/sweep-store-lock-6c45, once every pkg/ticket consumer
// on the machine re-checks lock file identity (shuttle/bump-pkg-ticket-7987).
// Ticket locks keep the age rule: an older process opens them afresh on each
// call rather than caching one.
func sweepLockEntry(locks string, e fs.DirEntry) {
	name := e.Name()
	path := filepath.Join(locks, name)
	if isStoreLock(name) {
		return
	}
	if strings.HasSuffix(name, ".lock") {
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() && time.Since(info.ModTime()) >= lockSweepAge {
			removeUnheldLockFile(path)
		}
		return
	}
	if i := strings.LastIndex(name, holderRecordInfix); i >= 0 {
		pid, err := strconv.Atoi(strings.TrimSuffix(name[i+len(holderRecordInfix):], ".tmp"))
		if err == nil && !processAlive(pid) {
			os.Remove(path)
		}
	}
}

// removeUnheldLockFile unlinks a lock file while holding its flock, so no
// process holds it as it goes; a process already waiting on it finds the file
// gone once granted the flock (isCurrentLockFile) and locks the new one.
func removeUnheldLockFile(path string) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return
	}
	defer f.Close()
	if held, _ := flockNB(f, syscall.LOCK_EX); !held {
		return
	}
	if current, _ := isCurrentLockFile(f, path); current {
		os.Remove(path)
	}
}

// isStoreLock reports whether a locks directory entry is a store lock
// (central.lockPath) rather than a ticket lock (lockFile), whose name always
// carries a dash between the store hash and the ticket ID.
func isStoreLock(name string) bool {
	return strings.HasSuffix(name, storeLockSuffix) && !strings.Contains(name, "-")
}

// mutateRetries bounds the fallback path's re-reads. A store outside this
// package cannot lock, so it can only retry; five attempts is the same bound
// Create uses for ID collisions.
const mutateRetries = 5

// Mutate applies fn to a ticket and writes the result, holding the store lock
// and the ticket's lock across the read, the change and the write. It is the
// write path for an accumulating change — a note, a dep, a link — where the new
// value is computed from the stored one and a conflict error would leave the
// caller with nothing to do but read and apply it again.
//
// fn receives the ticket as Store.Get returns it and must only mutate that
// struct. It must not reach the store through any entry point that takes the
// store lock: a write (Update, Mutate, Delete, SaveEdit), a listing, or a Get
// of an epic — each waits on the exclusive lock this call holds and returns
// ErrStoreLockTimeout rather than deadlocking. A Get of a leaf is a single
// file read and stays safe. fn must not change the ticket's ID either: the
// lock and the file are both keyed on it.
//
// A store that cannot lock (an implementation outside this package) falls back
// to Get/fn/Update, retrying on ErrConflict. That loses no data but re-runs fn.
func Mutate(store Store, id string, fn func(*Ticket) error) (*Ticket, error) {
	if m, ok := store.(mutator); ok {
		return m.mutate(id, fn)
	}
	var err error
	for i := 0; i < mutateRetries; i++ {
		var t *Ticket
		if t, err = store.Get(id); err != nil {
			return nil, err
		}
		if err = fn(t); err != nil {
			return nil, err
		}
		if err = store.Update(t); err == nil {
			return t, nil
		}
		if !errors.Is(err, ErrConflict) {
			return nil, err
		}
	}
	return nil, err
}

// mutator is the store side of Mutate. An unexported interface rather than a
// Store method so no implementation outside this package is forced to grow one.
type mutator interface {
	mutate(id string, fn func(*Ticket) error) (*Ticket, error)
}

var (
	_ mutator = (*FileStore)(nil)
	_ mutator = (*MultiStore)(nil)
)

// mutate holds the store lock and then the ticket's lock across the whole
// read-modify-write, so the state fn is handed is the state the write lands
// on. The ticket is read from its file under the ticket lock and given what a
// Get would have derived off the operation's snapshot; it writes through
// updateLocked rather than Update, which would wait on the store lock this
// call already holds.
func (s *FileStore) mutate(id string, fn func(*Ticket) error) (*Ticket, error) {
	if err := s.guardWrite(); err != nil {
		return nil, fmt.Errorf("update: %w", err)
	}
	var result *Ticket
	err := centralFor(s).write(s.Project, func(o *op) error {
		path, err := s.Resolve(id)
		if err != nil {
			return err
		}
		// Keyed on the resolved ID, not the caller's: a partial ID names a file,
		// and two callers spelling one ticket differently have to take the same
		// lock.
		resolved := strings.TrimSuffix(filepath.Base(path), ".md")
		release, err := s.lockTicket(resolved)
		if err != nil {
			return err
		}
		defer release()

		t, err := s.getStored(resolved)
		if err != nil {
			return err
		}
		o.stamp(FormatNamespacedID(s.Project, resolved), t)
		// The stored relationships, kept apart from the struct fn mutates: the
		// validation below tells a new reference from an existing one by them,
		// and RemoveDep filters a slice in place.
		prior := *t
		prior.Deps = copyStrings(t.Deps)
		prior.Links = copyStrings(t.Links)
		prior.DepCargo = maps.Clone(t.DepCargo)
		if err := fn(t); err != nil {
			return err
		}
		// The lock and the write are both keyed on the file this resolved to, so
		// a ticket that ends up under another ID — a mutation that renamed it, or
		// a file whose stored id disagrees with its own name — is refused rather
		// than written to a file nothing locked.
		if t.ID != resolved {
			return fmt.Errorf("%s reads as %s: a mutation writes the file it was read from, and these do not agree", resolved, t.ID)
		}
		if err := o.validate(s.Project, &prior, t); err != nil {
			return fmt.Errorf("update: %w", err)
		}
		if err := s.updateLocked(t); err != nil {
			return err
		}
		result = t
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

// mutate routes to the project store that owns the ticket, so the lock taken is
// the one that store's own writers take.
func (m *MultiStore) mutate(id string, fn func(*Ticket) error) (*Ticket, error) {
	proj, ticketID := ParseNamespacedID(id)
	if proj == "" {
		matched, err := m.resolveAcrossProjects(ticketID, (*FileStore).getStored)
		if err != nil {
			return nil, err
		}
		proj, ticketID = ParseNamespacedID(matched.ID)
	}
	store, err := m.storeFor(proj)
	if err != nil {
		return nil, err
	}
	// fn sees the namespaced ID Get would have handed it, and the bare half goes
	// back before the write — the same swap m.update makes around Update.
	t, err := store.mutate(ticketID, func(t *Ticket) error {
		t.ID = FormatNamespacedID(proj, t.ID)
		defer func() { _, t.ID = ParseNamespacedID(t.ID) }()
		return fn(t)
	})
	if err != nil {
		return nil, fmt.Errorf("project %s: %w", proj, err)
	}
	t.ID = FormatNamespacedID(proj, t.ID)
	return t, nil
}
