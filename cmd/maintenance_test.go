package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/internal/server"
	"github.com/EnderRealm/ticket/v8/pkg/journal"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The maintenance tests run Studio — the machine serving the store — in this
// process: its own HOME, its central store with a disposable bare remote, and
// project checkouts beside a second checkout of the same remote. Nothing here
// reaches the installed watcher or the machine's store.

const maintenanceToken = "studio-token"

// maintenanceClients admits one caller, the owner, by maintenanceToken.
func maintenanceClients(t *testing.T) *server.Clients {
	t.Helper()
	sum := sha256.Sum256([]byte(maintenanceToken))
	path := filepath.Join(t.TempDir(), "clients.yaml")
	body := fmt.Sprintf("clients:\n  - name: studio\n    owner: true\n    token_sha256: %s\n", hex.EncodeToString(sum[:]))
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	clients, err := server.LoadClients(path)
	if err != nil {
		t.Fatal(err)
	}
	return clients
}

// apiCall makes one authenticated request and decodes a 200 answer into out.
func apiCall(t *testing.T, method, url string, body, out any) {
	t.Helper()
	var reader io.Reader
	if body != nil {
		data, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(data)
	}
	req, err := http.NewRequest(method, url, reader)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+maintenanceToken)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, url, resp.StatusCode, data)
	}
	if out != nil {
		if err := json.Unmarshal(data, out); err != nil {
			t.Fatalf("%s %s: decode %s: %v", method, url, data, err)
		}
	}
}

// apiMaintenance is the maintenance object GET /api/status reports.
func apiMaintenance(t *testing.T, base string) server.MaintenanceStatus {
	t.Helper()
	var st struct {
		Maintenance *server.MaintenanceStatus `json:"maintenance"`
	}
	apiCall(t, http.MethodGet, base+"/api/status", nil, &st)
	if st.Maintenance == nil {
		t.Fatal("GET /api/status reports no maintenance")
	}
	return *st.Maintenance
}

// eventually polls cond until it holds or the deadline passes.
func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timed out waiting for %s", what)
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// mcpSessions opens and closes /mcp sessions from several clients at once,
// each listing the tools before it disconnects.
func mcpSessions(t *testing.T, base string) {
	t.Helper()
	var wg sync.WaitGroup
	errs := make(chan error, 12)
	for c := 0; c < 4; c++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < 3; i++ {
				transport := &gomcp.StreamableClientTransport{
					Endpoint:             base + "/mcp",
					HTTPClient:           &http.Client{Transport: bearer{token: maintenanceToken}},
					DisableStandaloneSSE: true,
				}
				s, err := gomcp.NewClient(&gomcp.Implementation{Name: "agent", Version: "test"}, nil).Connect(context.Background(), transport, nil)
				if err != nil {
					errs <- err
					return
				}
				if _, err := s.ListTools(context.Background(), nil); err != nil {
					errs <- err
				}
				s.Close()
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("mcp session: %v", err)
	}
}

// maintainedStudio is Studio's HOME and config: the central store at
// storeRoot, the project proj journalled and auto-closed from the checkout
// repo, and the given sync interval.
func maintainedStudio(t *testing.T, storeRoot, repo, interval string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv(project.StoreRootEnv, "")
	os.Unsetenv(project.StoreRootEnv)
	if err := os.MkdirAll(filepath.Join(storeRoot, "tickets", "proj"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := project.Save(project.Config{
		CentralRoot:  storeRoot,
		SyncInterval: interval,
		Projects: map[string]project.ProjectConfig{
			"proj": {Path: repo, Store: "central", AutoLink: true, AutoClose: true},
		},
		JournalDefaultsMigrated: true,
	}); err != nil {
		t.Fatal(err)
	}
}

// landingNotes counts the auto-close notes a ticket carries for any commit.
func landingNotes(tk *ticket.Ticket) int {
	n := 0
	for _, note := range tk.Notes {
		if strings.HasPrefix(note.Text, "auto-closed by commit") {
			n++
		}
	}
	return n
}

// The documented `tk server --listen ... --clients ...` resolves to the server
// command, and both flags stay required.
func TestServerCommandRegistered(t *testing.T) {
	cmd, _, err := rootCmd.Find([]string{"server", "--listen", "127.0.0.1:7600", "--clients", "clients.yaml"})
	if err != nil || cmd != serverCmd {
		t.Fatalf("rootCmd.Find(server) = %v, %v; want the server command", cmd, err)
	}
	err = serverCmd.ValidateRequiredFlags()
	if err == nil || !strings.Contains(err.Error(), "listen") || !strings.Contains(err.Error(), "clients") {
		t.Errorf("server with neither flag set: %v, want both required", err)
	}
}

// A tk server that refuses to start has run no maintenance: it never took the
// maintenance lock, and an uncommitted ticket and a pushed Closes: commit are
// left for the next cycle, which commits, pushes, journals and lands them.
func TestRefusedServerRunsNoMaintenance(t *testing.T) {
	for _, tc := range []struct {
		name string
		// refuse sets up what the start refuses and returns what undoes it.
		refuse  func(t *testing.T, storeRoot string) func()
		wantErr string
	}{
		{"TK_SOURCE set", func(t *testing.T, storeRoot string) func() {
			t.Setenv(ticket.SourceEnv, "someone")
			return func() { os.Unsetenv(ticket.SourceEnv) }
		}, ticket.SourceEnv},
		{"graph cannot be built", func(t *testing.T, storeRoot string) func() {
			if os.Geteuid() == 0 {
				t.Skip("root lists every directory")
			}
			dir := filepath.Join(storeRoot, "tickets")
			if err := os.Chmod(dir, 0); err != nil {
				t.Fatal(err)
			}
			undo := func() { os.Chmod(dir, 0o755) }
			t.Cleanup(undo)
			return undo
		}, "build the ticket graph"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storeRoot, bare := syncedStore(t)
			repo := checkout(t, "proj")
			maintainedStudio(t, storeRoot, repo, "1h")
			log.SetOutput(io.Discard)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })

			projStore := ticket.NewProjectFileStore(filepath.Join(storeRoot, "tickets", "proj"), "proj")
			mkCentral(t, projStore, "landed-0001", ticket.TypeFeature, ticket.StatusReady, "")
			repoBare := t.TempDir()
			runGit(t, repoBare, "init", "--bare", "-q")
			runGit(t, repo, "remote", "add", "origin", repoBare)
			commitClosing(t, repo, "landed-0001")
			runGit(t, repo, "push", "-q", "-u", "origin", "HEAD")

			gitState := func() string {
				var b strings.Builder
				for _, args := range [][]string{
					{"-C", storeRoot, "rev-parse", "HEAD"},
					{"-C", bare, "rev-parse", "HEAD"},
					{"-C", storeRoot, "status", "--porcelain", "-uall"},
				} {
					out, err := execCommand("git", args...)
					if err != nil {
						t.Fatalf("git %v: %v", args, err)
					}
					b.WriteString(out + "\n")
				}
				return b.String()
			}
			before := gitState()

			store, root, err := serveStore()
			if err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			clients := maintenanceClients(t)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			undo := tc.refuse(t, storeRoot)
			err = runServer(ctx, store, root, clients, ln)
			undo()
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("runServer = %v, want a refusal naming %q", err, tc.wantErr)
			}

			// Every cycle takes the lock first, so its file is there if one
			// so much as began.
			lockPath, err := maintenanceLockPath()
			if err != nil {
				t.Fatal(err)
			}
			if _, err := os.Stat(lockPath); !os.IsNotExist(err) {
				t.Errorf("a refused start took the maintenance lock: stat %s: %v", lockPath, err)
			}
			if after := gitState(); after != before {
				t.Errorf("a refused start changed the store's HEAD, remote or uncommitted files:\n--- before\n%s--- after\n%s", before, after)
			}
			if entries, err := journal.ReadEntries("proj"); err != nil || len(entries) != 0 {
				t.Errorf("journal after a refused start = %+v, %v; want none", entries, err)
			}
			if tk, err := projStore.Get("landed-0001"); err != nil {
				t.Error(err)
			} else if tk.Status != ticket.StatusReady || landingNotes(tk) != 0 {
				t.Errorf("a refused start landed landed-0001: status %s", tk.Status)
			}

			// With the refusal's cause gone, one cycle does all of it.
			m, err := newMaintenance()
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(m.release)
			m.tick(context.Background())
			if tk, err := projStore.Get("landed-0001"); err != nil || tk.Status != ticket.StatusDone {
				t.Errorf("landed-0001 after a cycle = %+v, %v; want it landed", tk, err)
			}
			if entries, err := journal.ReadEntries("proj"); err != nil || len(entries) == 0 {
				t.Errorf("journal after a cycle = %+v, %v; want the commit", entries, err)
			}
			if _, err := execCommand("git", "-C", bare, "show", "HEAD:tickets/proj/landed-0001.md"); err != nil {
				t.Errorf("the cycle did not push landed-0001: %v", err)
			}
		})
	}
}

// One tk server and a second contender share Studio. With /mcp clients coming
// and going, the server alone runs cycles and the contender none, reporting
// the server's pid; cycles continue with no client connected; and once the
// server stops, the contender takes over.
func TestHostedMaintenanceSingleOwner(t *testing.T) {
	storeRoot, _ := syncedStore(t)
	maintainedStudio(t, storeRoot, checkout(t, "proj"), "50ms")
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	store, root, err := serveStore()
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	serverCtx, stopServer := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- runServer(serverCtx, store, root, maintenanceClients(t), ln) }()
	stopped := false
	t.Cleanup(func() {
		if !stopped {
			stopServer()
			<-served
		}
	})

	eventually(t, "the server to own maintenance", func() bool {
		st := apiMaintenance(t, base)
		return st.Owner && st.Cycles >= 2 && st.Sync.LastAttempt != nil && st.Journal.LastCycle != nil
	})
	if st := apiMaintenance(t, base); st.HolderPID != os.Getpid() || st.Sync.LastError != "" || st.Sync.LastSuccess == nil {
		t.Fatalf("server maintenance = %+v, want this pid holding it and a clean sync", st)
	}

	contender, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	contenderCtx, stopContender := context.WithCancel(context.Background())
	go contender.run(contenderCtx, 50*time.Millisecond)
	t.Cleanup(func() {
		stopContender()
		<-contender.done
	})
	eventually(t, "the contender to see the holder", func() bool { return contender.Status().HolderPID != 0 })

	before := apiMaintenance(t, base).Cycles
	mcpSessions(t, base)
	eventually(t, "cycles while clients come and go", func() bool { return apiMaintenance(t, base).Cycles > before })

	idle := apiMaintenance(t, base).Cycles
	eventually(t, "cycles with no client connected", func() bool { return apiMaintenance(t, base).Cycles >= idle+3 })

	st := contender.Status()
	if st.Owner || st.Cycles != 0 || st.HolderPID != os.Getpid() || st.Sync.LastSuccess == nil || st.Journal.LastCycle != nil {
		t.Fatalf("contender maintenance = %+v, want no cycle run, the server's pid as holder and the server's sync", st)
	}

	stopServer()
	if err := <-served; err != nil {
		t.Fatalf("runServer: %v", err)
	}
	stopped = true
	eventually(t, "the contender to take over", func() bool {
		st := contender.Status()
		return st.Owner && st.Cycles >= 2 && st.Sync.LastAttempt != nil && st.Journal.LastCycle != nil
	})
}

// A Closes: commit lands its ticket only once it is pushed, whether Studio
// pushed it or a second checkout did while Studio's branch stayed behind; and
// after a restart every commit is still journalled, and landed, exactly once.
func TestHostedJournalRemoteLanding(t *testing.T) {
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare", "-q")
	studio := checkout(t, "studio")
	runGit(t, studio, "remote", "add", "origin", bare)
	runGit(t, studio, "push", "-q", "-u", "origin", "HEAD")
	other := t.TempDir()
	runGit(t, other, "clone", "-q", bare, ".")
	runGit(t, other, "config", "user.email", "other@test.com")
	runGit(t, other, "config", "user.name", "other")

	storeRoot := t.TempDir()
	maintainedStudio(t, storeRoot, studio, "1h")
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	store := ticket.NewProjectFileStore(filepath.Join(storeRoot, "tickets", "proj"), "proj")
	for _, tk := range []*ticket.Ticket{
		{ID: "tested-0001", Title: "Tested", Body: "\n## Acceptance Criteria\n\n- It works.\n  test: try it\n"},
		{ID: "plain-0002", Title: "Plain", Body: "\n## Acceptance Criteria\n\n- It builds.\n"},
	} {
		tk.Status, tk.Type, tk.Priority, tk.Created = ticket.StatusReady, ticket.TypeFeature, 2, time.Now()
		if err := store.Create(tk); err != nil {
			t.Fatal(err)
		}
	}

	commitClosing(t, studio, "tested-0001")
	studioHead, _ := execCommand("git", "-C", studio, "rev-parse", "HEAD")

	first, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	first.tick(context.Background())
	if tk, _ := store.Get("tested-0001"); tk.Status != ticket.StatusReady || landingNotes(tk) != 0 {
		t.Fatalf("an unpushed commit landed tested-0001: status %s", tk.Status)
	}
	if entries, _ := journal.ReadEntries("proj"); len(entries) != 0 {
		t.Fatalf("an unpushed commit was journalled: %+v", entries)
	}

	runGit(t, studio, "push", "-q")
	runGit(t, other, "pull", "-q")
	commitClosing(t, other, "plain-0002")
	runGit(t, other, "push", "-q")
	otherHead, _ := execCommand("git", "-C", other, "rev-parse", "HEAD")

	first.tick(context.Background())
	if got := first.Status().Journal.Projects["proj"]; got.Appended != 2 || got.Closed != 2 || got.Error != "" {
		t.Fatalf("journal cycle = %+v, want both pushed commits appended and landed", got)
	}
	if head, _ := execCommand("git", "-C", studio, "rev-parse", "HEAD"); head != studioHead {
		t.Errorf("Studio's branch moved from %s to %s; the cycle may only fetch", trimNL(studioHead), trimNL(head))
	}
	if _, err := os.Stat(filepath.Join(studio, "plain-0002.txt")); err == nil {
		t.Error("the cycle changed Studio's working tree")
	}
	first.release()

	restarted, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	restarted.tick(context.Background())
	restarted.release()
	if got := restarted.Status().Journal.Projects["proj"]; got.Appended != 0 || got.Closed != 0 || got.Error != "" {
		t.Errorf("journal cycle after restart = %+v, want nothing new", got)
	}

	for id, want := range map[string]ticket.Status{"tested-0001": ticket.StatusTesting, "plain-0002": ticket.StatusDone} {
		tk, err := store.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if tk.Status != want || landingNotes(tk) != 1 {
			t.Errorf("%s: status %s with %d landing notes, want %s with one", id, tk.Status, landingNotes(tk), want)
		}
	}
	entries, err := journal.ReadEntries("proj")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]int{}
	for _, e := range entries {
		seen[e.SHA]++
	}
	if len(entries) != 2 || seen[trimNL(studioHead)] != 1 || seen[trimNL(otherHead)] != 1 {
		t.Errorf("journal = %+v, want Studio's and the other checkout's commit once each", entries)
	}
}

// A push the remote rejects is reported with the last successful sync kept,
// by the holder, by a process that does not hold the lock, and by a holder
// restarted while the remote still refuses; once the remote accepts again,
// the next cycle pushes the edit made through the server with no new edit to
// prompt it, and the landing before the failure is not repeated.
func TestHostedSyncRecovery(t *testing.T) {
	storeRoot, bare := syncedStore(t)
	repo := checkout(t, "proj")
	maintainedStudio(t, storeRoot, repo, "1h")
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	store := ticket.NewProjectFileStore(filepath.Join(storeRoot, "tickets", "proj"), "proj")
	mkCentral(t, store, "landed-0001", ticket.TypeFeature, ticket.StatusReady, "")
	commitClosing(t, repo, "landed-0001")

	m, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.release)
	m.tick(context.Background())
	m.tick(context.Background())
	if tk, _ := store.Get("landed-0001"); tk.Status != ticket.StatusDone || landingNotes(tk) != 1 {
		t.Fatalf("landed-0001 did not land once: status %s", tk.Status)
	}
	if st := m.Status().Sync; st.LastError != "" || st.LastSuccess == nil {
		t.Fatalf("sync before the failure = %+v, want a clean cycle", st)
	}
	if remote, _ := execCommand("git", "-C", bare, "show", "HEAD:tickets/proj/landed-0001.md"); !contains(remote, "auto-closed by commit") {
		t.Fatalf("the landing was not pushed:\n%s", remote)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	base := "http://" + ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	live := ticket.NewLive(ticket.NewMultiStore(filepath.Join(storeRoot, "tickets")))
	start := func() (func() server.MaintenanceStatus, error) { return m.Status, nil }
	go func() { served <- server.Serve(ctx, live, storeRoot, maintenanceClients(t), ln, start, "test") }()
	t.Cleanup(func() {
		cancel()
		<-served
	})
	eventually(t, "the server to answer", func() bool {
		resp, err := http.Get(base + "/healthz")
		if err == nil {
			resp.Body.Close()
		}
		return err == nil
	})
	succeeded := apiMaintenance(t, base).Sync.LastSuccess

	hook := filepath.Join(bare, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\necho remote is refusing pushes >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	const edit = "kept through a failed push"
	apiCall(t, http.MethodPost, base+"/api/ticket_add_note", map[string]any{"id": "proj/seed", "text": edit}, nil)

	m.tick(context.Background())
	failed := apiMaintenance(t, base).Sync
	if !contains(failed.LastError, "push") || !contains(failed.LastError, "remote is refusing pushes") {
		t.Fatalf("status after the rejected push = %+v, want the push failure", failed)
	}
	if failed.LastSuccess == nil || !failed.LastSuccess.Equal(*succeeded) || !failed.LastAttempt.After(*succeeded) {
		t.Fatalf("status after the rejected push = %+v, want the last success kept at %s", failed, succeeded)
	}
	if remote, _ := execCommand("git", "-C", bare, "show", "HEAD:tickets/proj/seed.md"); contains(remote, edit) {
		t.Fatal("the edit reached the remote through a rejecting hook")
	}

	// A process that does not hold the lock reports the holder's failure and
	// last success.
	contender, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	contender.tick(context.Background())
	if st := contender.Status(); st.Owner || st.Sync.LastError != failed.LastError || st.Sync.LastSuccess == nil || !st.Sync.LastSuccess.Equal(*succeeded) {
		t.Fatalf("contender status during the failure = %+v, want the holder's failure and last success", st)
	}

	// A holder started while the remote still refuses keeps the last success
	// from before the restart; the server, no longer holding the lock, reports
	// the new holder's sync from here on.
	m.release()
	restarted, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(restarted.release)
	restarted.tick(context.Background())
	if st := restarted.Status().Sync; !contains(st.LastError, "remote is refusing pushes") || st.LastSuccess == nil || !st.LastSuccess.Equal(*succeeded) {
		t.Fatalf("status after a restart during the failure = %+v, want the failure with the last success kept at %s", st, succeeded)
	}
	if st := apiMaintenance(t, base); st.Owner || !contains(st.Sync.LastError, "remote is refusing pushes") || st.Sync.LastSuccess == nil || !st.Sync.LastSuccess.Equal(*succeeded) {
		t.Fatalf("server status while another process holds the lock = %+v, want the holder's failure", st)
	}

	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	restarted.tick(context.Background())
	recovered := apiMaintenance(t, base).Sync
	if recovered.LastError != "" || recovered.LastSuccess == nil || !recovered.LastSuccess.After(*succeeded) {
		t.Fatalf("status after recovery = %+v, want a clean cycle after %s", recovered, succeeded)
	}
	if remote, _ := execCommand("git", "-C", bare, "show", "HEAD:tickets/proj/seed.md"); !contains(remote, edit) {
		t.Errorf("the edit did not reach the remote:\n%s", remote)
	}
	var shown struct {
		Notes []struct {
			Text string `json:"text"`
		} `json:"notes"`
	}
	apiCall(t, http.MethodPost, base+"/api/ticket_show", map[string]any{"id": "proj/seed"}, &shown)
	if len(shown.Notes) != 1 || shown.Notes[0].Text != edit {
		t.Errorf("live graph notes on proj/seed = %+v, want the edit", shown.Notes)
	}
	if tk, _ := store.Get("landed-0001"); tk.Status != ticket.StatusDone || landingNotes(tk) != 1 {
		t.Errorf("landed-0001 after recovery: status %s with %d landing notes, want done with one", tk.Status, landingNotes(tk))
	}
	if remote, _ := execCommand("git", "-C", bare, "show", "HEAD:tickets/proj/landed-0001.md"); strings.Count(remote, "auto-closed by commit") != 1 {
		t.Errorf("the remote's landed-0001 carries the landing other than once:\n%s", remote)
	}
}

// The holder runs the cycles for every process on the machine, so a store
// configured after it started is synced from its next tick: a holder that
// started with no central root does not keep the machine from syncing.
func TestMaintenanceSyncsStoreConfiguredAfterStart(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv(project.StoreRootEnv, "")
	os.Unsetenv(project.StoreRootEnv)
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	m, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.release)
	m.tick(context.Background())
	if st := m.Status(); !st.Owner || st.Sync.LastAttempt != nil {
		t.Fatalf("status with no central root = %+v, want the lock held and no sync attempted", st)
	}

	storeRoot, bare := syncedStore(t)
	if err := project.Save(project.Config{CentralRoot: storeRoot, Projects: map[string]project.ProjectConfig{}, JournalDefaultsMigrated: true}); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "late.md"), ticketFile("late", "Late", ""), 0o644)
	m.tick(context.Background())
	if st := m.Status().Sync; st.LastError != "" || st.LastSuccess == nil {
		t.Fatalf("sync after the store was configured = %+v, want a clean cycle", st)
	}
	if _, err := execCommand("git", "-C", bare, "show", "HEAD:tickets/proj/late.md"); err != nil {
		t.Errorf("the ticket written after the store was configured did not reach the remote: %v", err)
	}
}
