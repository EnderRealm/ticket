package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/internal/server"
	"github.com/EnderRealm/ticket/v8/pkg/journal"
)

// maintenance is the machine's Git sync and journal cycles, run by whichever
// tk process holds the maintenance lock: `tk server`, a non-hosted `tk serve`
// or `tk watch run`. Every one of them ticks, and only the holder runs a
// cycle, so a machine running many servers syncs and journals once per tick
// rather than once per process, and two processes never sync or land the same
// commits side by side. The others try the lock each tick and take over when
// the holder exits.
//
// The lock is an flock on a file under ~/.ticket/state, beside the journal
// state and the watcher's pid file: the cycle reads and advances per-machine
// state there, it works for a watcher with no central root, and it puts no
// untracked file inside a store that may be nested in someone else's repo.
// flock belongs to the open file description, so the kernel drops it when its
// holder exits however it exits, and two opens in one process exclude each
// other as two processes do.
type maintenance struct {
	lockPath string
	done     chan struct{}
	// cancel ends the loop startMaintenance started; see stop.
	cancel context.CancelFunc

	// lock, summary and warned belong to the goroutine running the cycles.
	lock    *os.File
	summary string
	// warned is each project's warnings as last logged: a standing condition
	// (no upstream, an unreachable remote) is logged when it starts or
	// changes, not every cycle, and /api/status carries it meanwhile.
	warned map[string]string

	mu     sync.Mutex
	status server.MaintenanceStatus
}

// maintenanceLockPath is the lock file one process per machine holds to run
// sync and journal cycles. It carries the holder's pid for diagnosis.
func maintenanceLockPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".ticket", "state", "maintenance.lock"), nil
}

func newMaintenance() (*maintenance, error) {
	path, err := maintenanceLockPath()
	if err != nil {
		return nil, err
	}
	return &maintenance{lockPath: path, done: make(chan struct{}), warned: map[string]string{}}, nil
}

// syncStoreRoot is the central store a sync cycle runs on, or "" when there is
// none or it is not in a git repository. It is resolved every tick, as the
// journal cycle reloads its config: the holder runs the cycles for every
// process on the machine, so a store configured, put under git or moved after
// it started is synced from its next tick, not never.
func syncStoreRoot() string {
	storeRoot, err := project.CentralStoreRoot()
	if err != nil {
		return ""
	}
	// findGitRoot is only the gate — whether the store sits in a git repo at
	// all. The cycle operates on the store root itself; see syncCentralStore.
	if _, err := findGitRoot(storeRoot); err != nil {
		return ""
	}
	return storeRoot
}

// startMaintenance starts the maintenance loop for `tk serve` and `tk server`
// (who names it in the log), until ctx is cancelled or stop is called; call
// stop before exiting. Both cycles write to the store — sync commits and pushes the
// tree, the journal lands tickets — so neither runs under TK_STORE_ROOT, where
// the store is a sandbox nobody wants published: the result is nil and the
// log says why.
func startMaintenance(ctx context.Context, who string, interval time.Duration) (*maintenance, error) {
	_, isolated, err := project.StoreRootOverride()
	if err != nil {
		return nil, err
	}
	if isolated {
		// Otherwise an isolated process is indistinguishable on stderr from one
		// that is syncing and journalling the real store.
		log.Printf("%s: %s set — sync and journal watch disabled", who, project.StoreRootEnv)
		return nil, nil
	}

	if cfg, err := project.Load(); err == nil {
		migrateJournalDefaults(&cfg)
	} else {
		log.Printf("watch: load config: %v", err)
	}

	m, err := newMaintenance()
	if err != nil {
		return nil, err
	}
	ctx, m.cancel = context.WithCancel(ctx)
	go m.run(ctx, interval)
	return m, nil
}

// maintenanceStopTimeout bounds how long a stopping process waits for the
// maintenance cycle in flight. Cancelling the loop kills its remote git
// commands, but the local ones run to completion; past this the process exits
// regardless, and the kernel drops the lock with it.
const maintenanceStopTimeout = 10 * time.Second

// stop ends the loop startMaintenance started and waits for the cycle in
// flight, up to maintenanceStopTimeout. A process that exits mid-cycle drops
// the lock while the cycle's git commands carry on as orphans, and the next
// holder would start a cycle in the same repository beside them.
func (m *maintenance) stop() {
	m.cancel()
	select {
	case <-m.done:
	case <-time.After(maintenanceStopTimeout):
		log.Printf("maintenance: cycle still running after %s; exiting without it", maintenanceStopTimeout)
	}
}

// run ticks now and on every interval until ctx is cancelled, then gives the
// lock up so another process can take over at once.
func (m *maintenance) run(ctx context.Context, interval time.Duration) {
	defer close(m.done)
	defer m.release()
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		m.tick(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

// tick runs one sync cycle and one journal cycle when this process holds the
// maintenance lock, taking it if it is free, and nothing otherwise. ctx ends
// the cycles' remote git commands and the journal cycle between projects.
func (m *maintenance) tick(ctx context.Context) {
	if !m.acquire() {
		return
	}
	m.mu.Lock()
	m.status.Cycles++
	m.mu.Unlock()
	if storeRoot := syncStoreRoot(); storeRoot != "" {
		m.syncCycle(ctx, storeRoot)
	}
	m.journalCycle(ctx)
}

// acquire reports whether this process holds the maintenance lock, taking it
// when it is free and recording who holds it when it is not. A change of
// holder is logged once rather than every tick.
func (m *maintenance) acquire() bool {
	if m.lock != nil {
		return true
	}
	if err := os.MkdirAll(filepath.Dir(m.lockPath), 0o755); err != nil {
		log.Printf("maintenance: %v", err)
		return false
	}
	f, err := os.OpenFile(m.lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		log.Printf("maintenance: open lock: %v", err)
		return false
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			log.Printf("maintenance: lock %s: %v", m.lockPath, err)
			return false
		}
		holder := m.holderPID()
		m.mu.Lock()
		changed := m.status.HolderPID != holder || m.status.Owner
		m.status.Owner, m.status.HolderPID = false, holder
		m.mu.Unlock()
		if changed {
			log.Printf("maintenance: held by pid %d; this process runs no sync or journal cycle while it is", holder)
		}
		return false
	}
	pid := os.Getpid()
	if err := f.Truncate(0); err == nil {
		f.WriteAt([]byte(strconv.Itoa(pid)+"\n"), 0)
	}
	m.lock = f
	persisted := m.persistedSync()
	m.mu.Lock()
	m.status.Owner, m.status.HolderPID = true, pid
	// The sync status carries on from the previous holder's, so a last
	// success before a restart or takeover is still reported while the
	// remote goes on refusing pushes.
	m.status.Sync = persisted
	m.mu.Unlock()
	log.Printf("maintenance: pid %d runs the sync and journal cycles", pid)
	return true
}

// holderPID is the pid the holder wrote into the lock file, or 0 when it has
// not written one yet.
func (m *maintenance) holderPID() int {
	raw, err := os.ReadFile(m.lockPath)
	if err != nil {
		return 0
	}
	pid, _ := strconv.Atoi(strings.TrimSpace(string(raw)))
	return pid
}

// release gives the lock up. Closing the only descriptor drops the flock.
func (m *maintenance) release() {
	if m.lock == nil {
		return
	}
	m.lock.Close()
	m.lock = nil
	m.mu.Lock()
	m.status.Owner, m.status.HolderPID = false, 0
	m.mu.Unlock()
}

// syncCycle runs one sync cycle on storeRoot and records it. A failed cycle
// keeps the last successful one's time, and the next clean cycle clears the
// error.
func (m *maintenance) syncCycle(ctx context.Context, storeRoot string) {
	warning := syncCentralStore(ctx, storeRoot)
	if warning != "" {
		log.Printf("sync: %s", warning)
	}
	now := time.Now().UTC()
	m.mu.Lock()
	m.status.Sync.LastAttempt = &now
	m.status.Sync.LastError = warning
	if warning == "" {
		m.status.Sync.LastSuccess = &now
	}
	st := m.status.Sync
	m.mu.Unlock()
	if err := m.persistSync(st); err != nil {
		log.Printf("maintenance: %v", err)
	}
}

// syncStatusPath is the holder's sync status as of its last cycle, beside the
// lock: the processes that do not hold the lock report it, and the next holder
// carries it on.
func (m *maintenance) syncStatusPath() string {
	return filepath.Join(filepath.Dir(m.lockPath), "maintenance-sync.json")
}

func (m *maintenance) persistSync(st server.SyncStatus) error {
	return replaceJSON(m.syncStatusPath(), st)
}

// replaceJSON replaces the file at path with v through a rename, so a reader
// never sees a partial one.
func replaceJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), "."+strings.TrimSuffix(filepath.Base(path), ".json")+"-*.json")
	if err != nil {
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// persistedSync is the sync status the holder last wrote, empty when none has
// been written or it cannot be read.
func (m *maintenance) persistedSync() server.SyncStatus {
	var st server.SyncStatus
	if data, err := os.ReadFile(m.syncStatusPath()); err == nil {
		json.Unmarshal(data, &st)
	}
	return st
}

// journalCycle runs one journal watch cycle over every project with auto_link
// or auto_close on, and records each project's result. A cancelled ctx stops it
// before the next project.
func (m *maintenance) journalCycle(ctx context.Context) {
	cfg, err := project.Load()
	if err != nil {
		log.Printf("watch: load config: %v", err)
		m.recordJournal(fmt.Sprintf("load config: %v", err), nil)
		return
	}
	// The config is reloaded every cycle, so a project switched on or off
	// mid-run is reported once rather than every cycle or never; the first
	// cycle reports it too, since a watcher that journals nothing looks exactly
	// like a healthy one otherwise.
	if summary := journalingSummary(cfg); summary != m.summary {
		if m.summary == "" {
			log.Printf("watch: %s", summary)
		} else {
			log.Printf("watch: config changed: %s", summary)
		}
		m.summary = summary
	}

	projects := map[string]server.JournalProjectStatus{}
	for name, entry := range cfg.Projects {
		if ctx.Err() != nil {
			break
		}
		if !entry.AutoLink && !entry.AutoClose {
			continue
		}
		store, err := watchStoreFor(cfg, name)
		if err != nil {
			log.Printf("watch: %q: resolve store: %v", name, err)
			projects[name] = server.JournalProjectStatus{Error: fmt.Sprintf("resolve store: %v", err)}
			continue
		}
		result, err := journal.RunWatchCycle(ctx, name, entry, store)
		if warned := strings.Join(result.Warnings, "\n"); warned != m.warned[name] {
			for _, w := range result.Warnings {
				log.Printf("watch: %q: %s", name, w)
			}
			m.warned[name] = warned
		}
		st := server.JournalProjectStatus{Appended: result.Appended, Closed: result.Closed, Warnings: result.Warnings}
		if err != nil {
			log.Printf("watch: %q: %v", name, err)
			st.Error = err.Error()
		} else if result.Appended > 0 || result.Closed > 0 {
			log.Printf("watch: %q: appended %d, closed %d", name, result.Appended, result.Closed)
		}
		projects[name] = st
	}
	m.recordJournal("", projects)
}

func (m *maintenance) recordJournal(errText string, projects map[string]server.JournalProjectStatus) {
	now := time.Now().UTC()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.status.Journal = server.JournalStatus{LastCycle: &now, Error: errText, Projects: projects}
}

// Status is what the maintenance loop has done so far, for GET /api/status.
// While another process holds the lock, the sync status is that holder's, as
// it last wrote it.
func (m *maintenance) Status() server.MaintenanceStatus {
	m.mu.Lock()
	st := m.status
	m.mu.Unlock()
	if !st.Owner {
		st.Sync = m.persistedSync()
	}
	return st
}
