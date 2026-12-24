package ticket

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

// TestTicketLockExcludesASecondHolder pins the assumption the concurrency tests
// below rest on: flock belongs to the open file description, so two
// descriptors in one process exclude each other exactly as two processes do.
// Without that, every goroutine-based test here would pass vacuously.
func TestTicketLockExcludesASecondHolder(t *testing.T) {
	store, _ := testStore(t)

	release, err := store.lockTicket("held-0001")
	if err != nil {
		t.Fatalf("lockTicket: %v", err)
	}

	second := make(chan error, 1)
	go func() {
		r, err := store.lockTicket("held-0001")
		if err == nil {
			r()
		}
		second <- err
	}()

	select {
	case <-second:
		t.Fatal("a second holder took the lock while the first held it")
	case <-time.After(200 * time.Millisecond):
	}

	release()
	select {
	case err := <-second:
		if err != nil {
			t.Fatalf("second holder: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the second holder never acquired the lock after it was released")
	}
}

// TestMutateConcurrentAppendsKeepEveryNote is the lost-update reproduction:
// every writer appends to the same ticket, and every note has to survive.
// Against the read-modify-write this replaced, three or four of twenty did.
func TestMutateConcurrentAppendsKeepEveryNote(t *testing.T) {
	store, _ := testStore(t)
	if err := store.Create(sampleTicket("race-0001")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	const writers = 20
	var wg sync.WaitGroup
	errs := make([]error, writers)
	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = Mutate(store, "race-0001", func(t *Ticket) error {
				t.Notes = append(t.Notes, Note{Timestamp: time.Now().UTC(), Text: fmt.Sprintf("note %d", i)})
				return nil
			})
		}(i)
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
	}

	final, err := store.Get("race-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	texts := map[string]bool{}
	for _, n := range final.Notes {
		texts[n.Text] = true
	}
	if len(texts) != writers {
		t.Errorf("%d distinct notes survived, want %d", len(texts), writers)
	}

	// The atomic replace leaves nothing behind: the temp files are renamed onto
	// the target, and every error path removes its own.
	entries, err := os.ReadDir(store.Dir)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("store holds %d files after the writes, want only the ticket", len(entries))
	}
}

// TestMutateDisjointTicketsAllSucceed covers the other half: concurrent writers
// against different tickets never contend, since each takes only its own lock.
func TestMutateDisjointTicketsAllSucceed(t *testing.T) {
	store, _ := testStore(t)

	const tickets = 10
	const notesEach = 5
	for i := 0; i < tickets; i++ {
		if err := store.Create(sampleTicket(fmt.Sprintf("wide-%04d", i))); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}

	var wg sync.WaitGroup
	errs := make([]error, tickets*notesEach)
	for i := 0; i < tickets; i++ {
		for j := 0; j < notesEach; j++ {
			wg.Add(1)
			go func(i, j int) {
				defer wg.Done()
				_, errs[i*notesEach+j] = Mutate(store, fmt.Sprintf("wide-%04d", i), func(t *Ticket) error {
					t.Notes = append(t.Notes, Note{Timestamp: time.Now().UTC(), Text: fmt.Sprintf("note %d", j)})
					return nil
				})
			}(i, j)
		}
	}
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("writer %d: %v", i, err)
		}
	}
	for i := 0; i < tickets; i++ {
		id := fmt.Sprintf("wide-%04d", i)
		got, err := store.Get(id)
		if err != nil {
			t.Fatalf("Get %s: %v", id, err)
		}
		if len(got.Notes) != notesEach {
			t.Errorf("%s has %d notes, want %d", id, len(got.Notes), notesEach)
		}
	}
}

// TestLockIsPerTicketNotPerStore is the guarantee stated as a structural fact
// rather than a timing measurement: with one ticket's lock held, a write to
// another ticket still completes.
func TestLockIsPerTicketNotPerStore(t *testing.T) {
	store, _ := testStore(t)
	for _, id := range []string{"held-0001", "free-0002"} {
		if err := store.Create(sampleTicket(id)); err != nil {
			t.Fatalf("Create %s: %v", id, err)
		}
	}

	release, err := store.lockTicket("held-0001")
	if err != nil {
		t.Fatalf("lockTicket: %v", err)
	}
	defer release()

	done := make(chan error, 1)
	go func() {
		_, err := Mutate(store, "free-0002", func(t *Ticket) error {
			t.Notes = append(t.Notes, Note{Timestamp: time.Now().UTC(), Text: "unrelated"})
			return nil
		})
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("write to an unlocked ticket: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("a write to free-0002 blocked while held-0001 was locked — the lock is not per ticket")
	}
}

func TestUpdateRefusesAStaleRead(t *testing.T) {
	store, _ := testStore(t)
	if err := store.Create(sampleTicket("conf-0001")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	stale, err := store.Get("conf-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	winner, err := store.Get("conf-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}

	winner.Title = "Written first"
	if err := store.Update(winner); err != nil {
		t.Fatalf("Update: %v", err)
	}

	stale.Title = "Computed from what the winner replaced"
	err = store.Update(stale)
	if !errors.Is(err, ErrConflict) {
		t.Fatalf("Update of a stale read = %v, want ErrConflict", err)
	}
	if !strings.Contains(err.Error(), "conf-0001") {
		t.Errorf("error should name the ticket, got: %v", err)
	}

	got, err := store.Get("conf-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != "Written first" {
		t.Errorf("Title = %q, want the refused write to have left the winner's", got.Title)
	}
}

// TestUpdateTwiceFromOneRead covers the re-stamp after a write: a caller
// holding one ticket and updating it twice is not in conflict with itself.
func TestUpdateTwiceFromOneRead(t *testing.T) {
	store, _ := testStore(t)
	if err := store.Create(sampleTicket("twice-0001")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	got, err := store.Get("twice-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got.Title = "First"
	if err := store.Update(got); err != nil {
		t.Fatalf("first Update: %v", err)
	}
	got.Title = "Second"
	if err := store.Update(got); err != nil {
		t.Fatalf("second Update: %v", err)
	}
}

// TestUpdateWithoutAVersionWrites covers the compatibility escape: a ticket the
// caller built rather than read has nothing to compare against and is written
// unconditionally.
func TestUpdateWithoutAVersionWrites(t *testing.T) {
	store, _ := testStore(t)
	if err := store.Create(sampleTicket("fresh-0001")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	built := sampleTicket("fresh-0001")
	built.Title = "Built by the caller"
	if err := store.Update(built); err != nil {
		t.Fatalf("Update: %v", err)
	}
	got, err := store.Get("fresh-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if got.Title != "Built by the caller" {
		t.Errorf("Title = %q, want the unconditional write to have landed", got.Title)
	}
}

// TestUpdateRefusesAReadOnlyTicketFile covers the mode half of the atomic
// replace: renaming over a file does not consult the target's mode, so the
// refusal has to be explicit or a ticket someone protected would be replaced.
func TestUpdateRefusesAReadOnlyTicketFile(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores the read-only file mode this test relies on")
	}
	store, _ := testStore(t)
	if err := store.Create(sampleTicket("ro-0001")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	path := filepath.Join(store.Dir, "ro-0001.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if err := os.Chmod(path, 0o444); err != nil {
		t.Fatalf("chmod: %v", err)
	}
	t.Cleanup(func() { os.Chmod(path, 0o644) })

	got, err := store.Get("ro-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got.Title = "Should not land"
	if err := store.Update(got); !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("Update = %v, want fs.ErrPermission", err)
	}

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the refused write changed the file")
	}
}

// TestWritePreservesTheTargetsMode pins the other half: os.WriteFile left an
// existing file's mode alone, and a temp file plus rename publishes whatever
// the temp file carries — so a ticket stored at 0600 must not come back 0644.
func TestWritePreservesTheTargetsMode(t *testing.T) {
	store, _ := testStore(t)
	if err := store.Create(sampleTicket("mode-0001")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	path := filepath.Join(store.Dir, "mode-0001.md")
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatalf("chmod: %v", err)
	}

	got, err := store.Get("mode-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	got.Title = "Rewritten"
	if err := store.Update(got); err != nil {
		t.Fatalf("Update: %v", err)
	}

	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("mode = %v, want 0600 — the write widened it", info.Mode().Perm())
	}
}

// fallbackStore implements Store and nothing else. FileStore is held in a named
// field rather than embedded, so the mutate method is not promoted and Mutate
// takes its retry-on-conflict path — the only path on which fn is re-run.
type fallbackStore struct {
	inner    *FileStore
	afterGet func()
}

func (f *fallbackStore) Get(id string) (*Ticket, error) {
	t, err := f.inner.Get(id)
	if f.afterGet != nil {
		f.afterGet()
	}
	return t, err
}
func (f *fallbackStore) List() ([]*Ticket, error) { return f.inner.List() }
func (f *fallbackStore) Create(t *Ticket) error   { return f.inner.Create(t) }
func (f *fallbackStore) Update(t *Ticket) error   { return f.inner.Update(t) }
func (f *fallbackStore) Delete(id string) error   { return f.inner.Delete(id) }

func TestMutateFallbackRetriesOnConflict(t *testing.T) {
	inner, _ := testStore(t)
	if err := inner.Create(sampleTicket("fb-0001")); err != nil {
		t.Fatalf("Create: %v", err)
	}
	store := &fallbackStore{inner: inner}

	// One interfering write, landing after the first read: the first attempt's
	// Update is then computed from state the store no longer holds.
	interfered := false
	store.afterGet = func() {
		if interfered {
			return
		}
		interfered = true
		other, err := inner.Get("fb-0001")
		if err != nil {
			t.Fatalf("interfering Get: %v", err)
		}
		other.Notes = append(other.Notes, Note{Timestamp: time.Now().UTC(), Text: "interloper"})
		if err := inner.Update(other); err != nil {
			t.Fatalf("interfering Update: %v", err)
		}
	}

	calls := 0
	got, err := Mutate(store, "fb-0001", func(tk *Ticket) error {
		calls++
		tk.Notes = append(tk.Notes, Note{Timestamp: time.Now().UTC(), Text: "mine"})
		return nil
	})
	if err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	if calls != 2 {
		t.Errorf("fn ran %d times, want 2 — the conflict should have re-read and re-applied", calls)
	}

	final, err := inner.Get("fb-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	texts := map[string]bool{}
	for _, n := range final.Notes {
		texts[n.Text] = true
	}
	if !texts["interloper"] || !texts["mine"] {
		t.Errorf("notes = %v, want both writes to have survived", texts)
	}
	if len(got.Notes) != len(final.Notes) {
		t.Errorf("returned ticket has %d notes, stored has %d", len(got.Notes), len(final.Notes))
	}
}

// TestNoReaderSeesAPartialTicket is what the atomic replace buys: os.WriteFile
// truncated before writing, so a concurrent reader could observe zero bytes.
func TestNoReaderSeesAPartialTicket(t *testing.T) {
	store, _ := testStore(t)
	tk := sampleTicket("torn-0001")
	tk.Body = "\n" + strings.Repeat("filler line to make the write worth interrupting\n", 2000)
	if err := store.Create(tk); err != nil {
		t.Fatalf("Create: %v", err)
	}
	path := filepath.Join(store.Dir, "torn-0001.md")

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			if _, err := Mutate(store, "torn-0001", func(t *Ticket) error {
				t.Notes = append(t.Notes, Note{Timestamp: time.Now().UTC(), Text: fmt.Sprintf("note %d", i)})
				return nil
			}); err != nil {
				t.Errorf("write %d: %v", i, err)
				return
			}
		}
	}()

	for i := 0; i < 500; i++ {
		data, err := os.ReadFile(path)
		if err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("read %d: %v", i, err)
		}
		if len(data) == 0 {
			close(stop)
			wg.Wait()
			t.Fatalf("read %d observed a zero-length ticket file", i)
		}
		got, err := Parse(strings.NewReader(string(data)))
		if err != nil {
			close(stop)
			wg.Wait()
			t.Fatalf("read %d observed an unparseable ticket: %v", i, err)
		}
		if got.ID != "torn-0001" {
			close(stop)
			wg.Wait()
			t.Fatalf("read %d observed ID %q, want torn-0001", i, got.ID)
		}
	}
	close(stop)
	wg.Wait()
}

func TestMultiStoreMutate(t *testing.T) {
	ms, _ := testMultiStore(t, "proj")
	if err := ms.Create(sampleTicket("proj/multi-0001")); err != nil {
		t.Fatalf("Create: %v", err)
	}

	got, err := Mutate(ms, "multi-0001", func(t *Ticket) error {
		if t.ID != "proj/multi-0001" {
			return fmt.Errorf("fn saw ID %q, want the namespaced one", t.ID)
		}
		t.Notes = append(t.Notes, Note{Timestamp: time.Now().UTC(), Text: "through the multistore"})
		return nil
	})
	if err != nil {
		t.Fatalf("Mutate: %v", err)
	}
	if got.ID != "proj/multi-0001" {
		t.Errorf("returned ID = %q, want proj/multi-0001", got.ID)
	}

	stored, err := ms.Get("proj/multi-0001")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if len(stored.Notes) != 1 {
		t.Errorf("notes = %d, want 1", len(stored.Notes))
	}
}

// sandboxCache points the user cache directory at a fresh temp tree and returns
// it, so a test can plant what lives under <cache>/tk.
func sandboxCache(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatalf("UserCacheDir: %v", err)
	}
	return cache
}

// TestLocksDirRefusesASymlink: MkdirAll accepts a locks directory that is a
// symlink to one someone else controls; the Lstat after it does not.
func TestLocksDirRefusesASymlink(t *testing.T) {
	cache := sandboxCache(t)
	if err := os.MkdirAll(filepath.Join(cache, "tk"), 0o700); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	elsewhere := t.TempDir()
	locks := filepath.Join(cache, "tk", "locks")
	if err := os.Symlink(elsewhere, locks); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if _, err := locksDir(); err == nil || !strings.Contains(err.Error(), locks) {
		t.Fatalf("locksDir = %v, want a refusal naming %s", err, locks)
	}
	store, _ := testStore(t)
	if err := store.Create(sampleTicket("lockdir-0001")); err == nil {
		t.Error("Create succeeded with the locks directory redirected")
	}
	entries, err := os.ReadDir(elsewhere)
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 0 {
		t.Errorf("%d lock files landed in the link's target, want none", len(entries))
	}
}

// TestLockOpenRefusesASymlink: a symlink planted at a lock file's path is
// refused rather than followed by the O_CREATE open.
func TestLockOpenRefusesASymlink(t *testing.T) {
	sandboxCache(t)
	store, _ := testStore(t)
	path, err := store.lockFile("planted-0001")
	if err != nil {
		t.Fatalf("lockFile: %v", err)
	}
	target := filepath.Join(t.TempDir(), "created-through-the-link")
	if err := os.Symlink(target, path); err != nil {
		t.Fatalf("Symlink: %v", err)
	}

	if release, err := store.lockTicket("planted-0001"); err == nil {
		release()
		t.Fatal("lockTicket followed a symlink planted at the lock path")
	}
	if _, err := os.Lstat(target); !os.IsNotExist(err) {
		t.Errorf("the link's target exists (%v), want the open to have created nothing", err)
	}
}

// deadPid is the pid of a process that has exited.
func deadPid(t *testing.T) int {
	t.Helper()
	cmd := exec.Command("true")
	if err := cmd.Run(); err != nil {
		t.Fatalf("run true: %v", err)
	}
	return cmd.Process.Pid
}

// Lock files outlive the stores they were made for. A process's first lock in
// a locks directory sweeps the ticket lock files nothing has touched in a day,
// and the holder records of processes that have exited, so the directory does
// not grow with every ticket ever locked.
func TestLockFilesOfGoneStoresAreSwept(t *testing.T) {
	cache := sandboxCache(t)
	locks := filepath.Join(cache, "tk", "locks")
	if err := os.MkdirAll(locks, 0o700); err != nil {
		t.Fatal(err)
	}
	gone := filepath.Join(locks, "0123456789ab")
	stale := []string{
		gone + "-gone-0001.lock",
		gone + ".store.holder." + strconv.Itoa(deadPid(t)),
	}
	old := time.Now().Add(-48 * time.Hour)
	for _, p := range stale {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	store, _ := testStore(t)
	mustCreate(t, store, sampleTicket("live-0001"))

	deadline := time.Now().Add(5 * time.Second)
	for {
		var remaining []string
		for _, p := range stale {
			if _, err := os.Lstat(p); err == nil {
				remaining = append(remaining, filepath.Base(p))
			}
		}
		if len(remaining) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("still in the locks directory 5s after a write through it: %v", remaining)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// The sweep removes a lock file under its flock. A ticket lock opened before
// the removal and granted after it is on a file no longer in the directory,
// and a writer arriving later opens a new one: the first must notice and move
// to the file the path names, or the two exclude nothing.
func TestTicketLockFollowsItsFileWhenSwept(t *testing.T) {
	store, _ := testStore(t)
	path, err := store.lockFile("swept-0001")
	if err != nil {
		t.Fatal(err)
	}
	sweeper, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Flock(int(sweeper.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	type locked struct {
		release func()
		err     error
	}
	first := make(chan locked, 1)
	go func() {
		release, err := store.lockTicket("swept-0001")
		first <- locked{release, err}
	}()
	waitBlockedInLockTicket(t)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	sweeper.Close()
	got := <-first
	if got.err != nil {
		t.Fatalf("lockTicket: %v", got.err)
	}

	// A writer arriving now opens the file the path names; the first must
	// hold that one.
	later, err := openLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer later.Close()
	if held, err := flockNB(later, syscall.LOCK_EX); err != nil || held {
		got.release()
		t.Fatalf("flock on the file the path names = %v, %v; want it held by the first writer: the first is on the removed file", held, err)
	}
	got.release()
	if held, err := flockNB(later, syscall.LOCK_EX); err != nil || !held {
		t.Fatalf("flock after the first writer released = %v, %v; want it granted", held, err)
	}
}

// waitBlockedInLockTicket waits until a goroutine of this process is in
// lockTicket's flock, which it reaches only after opening the lock file.
func waitBlockedInLockTicket(t *testing.T) {
	t.Helper()
	buf := make([]byte, 1<<20)
	deadline := time.Now().Add(5 * time.Second)
	for {
		n := runtime.Stack(buf, true)
		for _, g := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(g, "syscall.Flock(") && strings.Contains(g, ".lockTicket(") {
				return
			}
		}
		if time.Now().After(deadline) {
			t.Fatal("no goroutine reached lockTicket's flock within 5s")
		}
		time.Sleep(time.Millisecond)
	}
}

// The same for the store lock, whose descriptor a process keeps between
// holds: once the file is removed, the cached descriptor is on a file no
// other process will open, and taking the flock on it excludes nobody. The
// sweep keeps store locks for now (sweepLockEntry); a cleaner other than it
// can still remove one.
func TestStoreLockFollowsItsFileWhenSwept(t *testing.T) {
	orig := storeLockTimeout
	storeLockTimeout = 200 * time.Millisecond
	t.Cleanup(func() { storeLockTimeout = orig })

	_, ms := centralFixture(t, true)
	path, err := centralForMulti(ms).lockPath()
	if err != nil {
		t.Fatal(err)
	}
	release, err := acquireStoreLock(path, true)
	if err != nil {
		t.Fatal(err)
	}
	release()
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	_, wait := holdLockFileInAnotherProcess(t, path, time.Second)
	defer wait()

	release, err = acquireStoreLock(path, true)
	if err == nil {
		release()
		t.Fatal("this process and the helper both hold the store lock: the cached descriptor is on the removed file")
	}
	if !errors.Is(err, ErrStoreLockTimeout) {
		t.Fatalf("acquireStoreLock = %v, want ErrStoreLockTimeout", err)
	}
}

// The sweep leaves a lock file some process holds, however old, and one made
// within lockSweepAge, and a holder record of a process still running; and it
// runs at most once per lockSweepInterval across processes.
func TestLockSweepKeepsWhatIsInUse(t *testing.T) {
	locks := t.TempDir()
	old := time.Now().Add(-2 * lockSweepAge)
	held := filepath.Join(locks, "0123456789ab-held-0001.lock")
	recent := filepath.Join(locks, "0123456789ab-recent-0001.lock")
	live := filepath.Join(locks, "0123456789ab.store.holder."+strconv.Itoa(os.Getpid()))
	for _, p := range []string{held, recent, live} {
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{held, live} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}
	f, err := os.Open(held)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		t.Fatal(err)
	}

	sweepLocks(locks)
	for _, p := range []string{held, recent, live} {
		if _, err := os.Lstat(p); err != nil {
			t.Errorf("the sweep removed %s: %v", filepath.Base(p), err)
		}
	}

	if !claimLockSweep(locks) {
		t.Fatal("no sweep claimed in a directory never swept")
	}
	if claimLockSweep(locks) {
		t.Error("a second sweep claimed within lockSweepInterval of the first")
	}
	marker := filepath.Join(locks, lockSweepMarker)
	stale := time.Now().Add(-2 * lockSweepInterval)
	if err := os.Chtimes(marker, stale, stale); err != nil {
		t.Fatal(err)
	}
	if !claimLockSweep(locks) {
		t.Error("no sweep claimed lockSweepInterval after the last")
	}
}

// A process that claims the sweep and stops before finishing it, as a
// short-lived CLI can over a directory of tens of thousands of files, holds
// the others off only for lockSweepLease; a finished sweep holds them off for
// lockSweepInterval. A process that keeps running sweeps again once the
// interval has passed.
func TestUnfinishedLockSweepHoldsOffOthersOnlyForItsLease(t *testing.T) {
	locks := t.TempDir()
	marker := filepath.Join(locks, lockSweepMarker)
	setMarker := func(at time.Time) {
		t.Helper()
		if err := os.Chtimes(marker, at, at); err != nil {
			t.Fatal(err)
		}
	}
	ageMarker := func(by time.Duration) {
		t.Helper()
		info, err := os.Lstat(marker)
		if err != nil {
			t.Fatal(err)
		}
		setMarker(info.ModTime().Add(-by))
	}
	sweptBy := func(start func()) {
		t.Helper()
		stale := filepath.Join(locks, fmt.Sprintf("stale-%d.lock", time.Now().UnixNano()))
		if err := os.WriteFile(stale, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-2 * lockSweepAge)
		if err := os.Chtimes(stale, old, old); err != nil {
			t.Fatal(err)
		}
		start()
		deadline := time.Now().Add(5 * time.Second)
		for {
			_, err := os.Lstat(stale)
			_, running := lockSweeps.Load(locks)
			if errors.Is(err, fs.ErrNotExist) && !running {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("sweep not finished 5s after it started: %s present = %v, running = %v", filepath.Base(stale), err == nil, running)
			}
			time.Sleep(time.Millisecond)
		}
	}

	if !claimLockSweep(locks) {
		t.Fatal("no sweep claimed in a directory never swept")
	}
	if claimLockSweep(locks) {
		t.Error("a second sweep claimed within the lease of an unfinished one")
	}
	ageMarker(lockSweepLease + time.Second)
	if !claimLockSweep(locks) {
		t.Fatal("a sweep claimed and never finished still holds off the next past its lease")
	}

	setMarker(time.Now().Add(-2 * lockSweepInterval))
	sweptBy(func() { startLockSweep(locks) })
	ageMarker(lockSweepLease + time.Second)
	if claimLockSweep(locks) {
		t.Error("a finished sweep held off the next only for the lease, not lockSweepInterval")
	}

	setMarker(time.Now().Add(-2 * lockSweepInterval))
	sweptBy(func() { startLockSweep(locks) })
}

// A process built before the sweep keeps one descriptor per store lock and
// never checks it against the path. While the store exists, the sweep must
// leave that file in place however old it is, or the old process locks a
// removed inode while every newer one locks the file the path names.
func TestStoreLockOfALiveStoreOutlivesTheSweep(t *testing.T) {
	sandboxCache(t)
	_, ms := centralFixture(t, true)
	path, err := centralForMulti(ms).lockPath()
	if err != nil {
		t.Fatal(err)
	}
	cached, err := openLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer cached.Close()
	old := time.Now().Add(-2 * lockSweepAge)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}

	sweepLocks(filepath.Dir(path))
	held, err := cached.Stat()
	if err != nil {
		t.Fatal(err)
	}
	named, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("the sweep removed the lock file of a store that still exists: %v", err)
	}
	if !os.SameFile(held, named) {
		t.Fatal("the lock file the path names is not the one the cached descriptor holds")
	}
}

// The same once the store's directory is gone, as when it is removed or its
// volume is unmounted: the directory can come back at the same path while the
// older process still runs, so its absence is no sign the descriptor is idle.
// A ticket lock as old beside it is still removed.
func TestStoreLockOfAGoneStoreOutlivesTheSweep(t *testing.T) {
	sandboxCache(t)
	root, ms := centralFixture(t, true)
	path, err := centralForMulti(ms).lockPath()
	if err != nil {
		t.Fatal(err)
	}
	cached, err := openLockFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer cached.Close()
	ticketLock := strings.TrimSuffix(path, storeLockSuffix) + "-gone-0001.lock"
	if err := os.WriteFile(ticketLock, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(root); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-2 * lockSweepAge)
	for _, p := range []string{path, ticketLock} {
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
	}

	sweepLocks(filepath.Dir(path))
	held, err := cached.Stat()
	if err != nil {
		t.Fatal(err)
	}
	named, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("the sweep removed the lock file of a store whose directory is gone: %v", err)
	}
	if !os.SameFile(held, named) {
		t.Fatal("the lock file the path names is not the one the cached descriptor holds")
	}
	if _, err := os.Lstat(ticketLock); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("an old unheld ticket lock survived the sweep: %v", err)
	}
}
