package ticket

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// The writer helper protocol: the test binary is re-run with the variables
// below naming a central store root and the lock file guarding it, and adds
// liveWrites notes to liveWriteTicket there. That is another tk process
// writing the store. It is given this process's cache variables too, since
// TestMain points each test process at a cache, and so at locks, of its own.
const (
	liveWriterRootEnv     = "TK_TEST_LIVE_WRITER_ROOT"
	liveWriterLockEnv     = "TK_TEST_LIVE_WRITER_LOCK"
	liveWriterHomeEnv     = "TK_TEST_LIVE_WRITER_HOME"
	liveWriterXDGCacheEnv = "TK_TEST_LIVE_WRITER_XDG_CACHE"
	liveWriteTicket       = "warp/w-0001"
	liveWrites            = 5
)

func TestLiveWriterHelperProcess(t *testing.T) {
	root := os.Getenv(liveWriterRootEnv)
	if root == "" {
		t.Skip("helper process entry point")
	}
	t.Setenv("HOME", os.Getenv(liveWriterHomeEnv))
	t.Setenv("XDG_CACHE_HOME", os.Getenv(liveWriterXDGCacheEnv))
	ms := NewMultiStore(filepath.Join(root, "tickets"))
	if path, err := centralForMulti(ms).lockPath(); err != nil || path != os.Getenv(liveWriterLockEnv) {
		t.Fatalf("lock path %s, %v; the parent process locks %s", path, err, os.Getenv(liveWriterLockEnv))
	}
	if err := addLiveNotes(ms); err != nil {
		t.Fatal(err)
	}
}

func writeInAnotherProcess(root string, live *Live) error {
	path, err := live.c.lockPath()
	if err != nil {
		return err
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestLiveWriterHelperProcess$")
	cmd.Env = append(os.Environ(),
		liveWriterRootEnv+"="+root,
		liveWriterLockEnv+"="+path,
		liveWriterHomeEnv+"="+os.Getenv("HOME"),
		liveWriterXDGCacheEnv+"="+os.Getenv("XDG_CACHE_HOME"),
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w\n%s", err, out)
	}
	return nil
}

func addLiveNotes(s Store) error {
	for i := range liveWrites {
		if _, err := Mutate(s, liveWriteTicket, func(t *Ticket) error {
			t.Notes = append(t.Notes, Note{Timestamp: time.Now().UTC(), Text: fmt.Sprintf("write %d", i)})
			return nil
		}); err != nil {
			return err
		}
	}
	return nil
}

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

// Reads that overlap without a break hold up neither a writer in this process
// nor one in another.
func TestLiveReadersDoNotStarveWriters(t *testing.T) {
	const readers = 16
	const bound = 5 * time.Second // well inside storeLockTimeout

	writers := []struct {
		name  string
		write func(root string, live *Live) error
	}{
		{"in process", func(_ string, live *Live) error { return addLiveNotes(live.Store()) }},
		{"another process", writeInAnotherProcess},
	}
	for _, w := range writers {
		t.Run(w.name, func(t *testing.T) {
			root, ms := centralFixture(t, true)
			mustCreate(t, ms, mk(liveWriteTicket, StatusOpen))
			live := NewLive(ms)

			stop := make(chan struct{})
			var reading, done sync.WaitGroup
			reading.Add(readers)
			for range readers {
				done.Go(func() {
					first := sync.OnceFunc(reading.Done)
					defer first()
					for {
						select {
						case <-stop:
							return
						default:
						}
						if _, err := live.Snapshot(); err != nil {
							t.Errorf("Snapshot: %v", err)
							return
						}
						first()
					}
				})
			}
			reading.Wait()

			written := make(chan error, 1)
			go func() { written <- w.write(root, live) }()
			var err error
			select {
			case err = <-written:
				close(stop)
			case <-time.After(bound):
				t.Errorf("%d writes did not complete within %v of continuous reads", liveWrites, bound)
				close(stop)
				err = <-written
			}
			done.Wait()
			if err != nil {
				t.Fatal(err)
			}
			snap, err := live.Snapshot()
			if err != nil {
				t.Fatal(err)
			}
			if tk, _ := snap.Get(liveWriteTicket); len(tk.Notes) != liveWrites {
				t.Errorf("the next read has %d notes, want %d", len(tk.Notes), liveWrites)
			}
		})
	}
}

// waitLiveReadersQueued waits until n goroutines are queued on Live's mutex
// inside Snapshot, and reports whether they all got there.
func waitLiveReadersQueued(n int) bool {
	buf := make([]byte, 1<<20)
	deadline := time.Now().Add(5 * time.Second)
	for {
		queued := 0
		for _, g := range strings.Split(string(buf[:runtime.Stack(buf, true)]), "\n\n") {
			if strings.Contains(g, "sync.(*Mutex).Lock(") && strings.Contains(g, ".(*Live).Snapshot(") {
				queued++
			}
		}
		if queued >= n {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(time.Millisecond)
	}
}

// While one reader rebuilds, the readers queued behind it have no hold on the
// store lock, and they return the graph it built rather than building again.
func TestLiveQueuedReadersShareOneHoldAndOneBuild(t *testing.T) {
	const queued = 8
	_, ms := centralFixture(t, true)
	mustCreate(t, ms, mk(liveWriteTicket, StatusOpen))
	live := NewLive(ms)
	path, err := live.c.lockPath()
	if err != nil {
		t.Fatal(err)
	}

	type read struct {
		snap *Snapshot
		err  error
	}
	reads := make(chan read, queued)
	var built *Snapshot
	live.OnBuild = func(snap *Snapshot) {
		if built != nil {
			return
		}
		built = snap
		for range queued {
			go func() {
				snap, err := live.Snapshot()
				reads <- read{snap, err}
			}()
		}
		if !waitLiveReadersQueued(queued) {
			t.Errorf("%d readers did not queue behind the build", queued)
		}
		storeLocks.Lock()
		holds := storeLocks.held[path].readers
		storeLocks.Unlock()
		if holds != 1 {
			t.Errorf("%d shared holds during a build with %d readers queued, want 1", holds, queued)
		}
	}
	if _, err := live.Snapshot(); err != nil {
		t.Fatal(err)
	}
	for range queued {
		if r := <-reads; r.err != nil || r.snap != built {
			t.Errorf("queued reader: same graph %t, error %v; want the graph just built", r.snap == built, r.err)
		}
	}
	if n := live.Builds(); n != 1 {
		t.Errorf("builds = %d, want 1", n)
	}
}

// Readers queued behind one that times out on a stuck writer fail with it: the
// wait is one storeLockTimeout for all of them, not one each in turn.
func TestLiveQueuedReadersTimeOutTogether(t *testing.T) {
	orig := storeLockTimeout
	storeLockTimeout = 500 * time.Millisecond
	t.Cleanup(func() { storeLockTimeout = orig })

	const readers = 8
	_, ms := centralFixture(t, true)
	mustCreate(t, ms, mk(liveWriteTicket, StatusOpen))
	live := NewLive(ms)
	path, err := live.c.lockPath()
	if err != nil {
		t.Fatal(err)
	}
	release, err := acquireStoreLock(path, true)
	if err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	failed := make(chan error, readers)
	for range readers {
		go func() {
			_, err := live.Snapshot()
			failed <- err
		}()
	}
	for range readers {
		if err := <-failed; !errors.Is(err, ErrStoreLockTimeout) {
			t.Errorf("Snapshot = %v, want ErrStoreLockTimeout", err)
		}
	}
	if waited := time.Since(started); waited > readers*storeLockTimeout/2 {
		t.Errorf("%d readers took %v to time out, want about one %v wait", readers, waited, storeLockTimeout)
	}

	release()
	if _, err := live.Snapshot(); err != nil {
		t.Errorf("Snapshot after the writer let go: %v", err)
	}
}
