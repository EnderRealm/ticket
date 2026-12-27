package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/journal"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	gomcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The cutover tests rehearse docs/rollout-hosted-tk.md on a disposable Studio:
// an operator HOME whose config names the central store, a store with a bare
// remote, project checkouts, and tk processes that are their own processes and
// named tk, so scripts/hosted-cutover-check.sh finds them in the process list
// as it finds the real ones.

type cutoverStudio struct {
	t *testing.T
	// op is the operator's HOME, whose config names the store until the switch
	// and the server after it. service is the server's own HOME: a tk server
	// refuses to run on a config that names one, and stops syncing if its
	// config gains one. The two share the journal state and the locks.
	op, service string
	store, bare string
	repos       map[string]string
	bin         string
	url         string
	clients     string
	// pids are the tk processes started here, live or gone, which is all the
	// check's process list shows.
	pids []int
}

// newCutoverStudio is a store holding alpha, beta and Root, its bare remote,
// and a checkout of each project; alpha's has a remote.
func newCutoverStudio(t *testing.T) *cutoverStudio {
	t.Helper()
	os.Unsetenv(project.StoreRootEnv)
	store, bare := syncedStore(t)
	s := &cutoverStudio{t: t, op: t.TempDir(), service: t.TempDir(), store: store, bare: bare, bin: t.TempDir(), repos: map[string]string{}}
	t.Setenv("HOME", s.op)
	if err := os.Symlink(os.Args[0], filepath.Join(s.bin, "tk")); err != nil {
		t.Fatal(err)
	}

	cfg := project.Config{CentralRoot: store, SyncInterval: "200ms", JournalDefaultsMigrated: true, Projects: map[string]project.ProjectConfig{}}
	for _, ns := range []string{"alpha", "beta", project.RootNamespace} {
		if err := os.MkdirAll(filepath.Join(store, "tickets", ns), 0o755); err != nil {
			t.Fatal(err)
		}
		if ns != project.RootNamespace {
			s.repos[ns] = checkout(t, "studio "+ns)
			cfg.Projects[ns] = project.ProjectConfig{Path: s.repos[ns], Store: "central", AutoLink: true, AutoClose: true}
		}
	}
	origin := t.TempDir()
	runGit(t, origin, "init", "--bare", "-q")
	runGit(t, s.repos["alpha"], "remote", "add", "origin", origin)
	runGit(t, s.repos["alpha"], "push", "-q", "-u", "origin", "HEAD")
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ticket.CatalogPath(store), []byte("required_features: [root-namespace, cross-project-parents]\nnamespaces:\n  _root: {kind: root}\n  alpha: {kind: project}\n  beta: {kind: project}\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	writeClientConfig(t, s.service, project.Config{CentralRoot: store, SyncInterval: "200ms", Projects: map[string]project.ProjectConfig{
		"alpha": {Path: s.repos["alpha"]}, "beta": {Path: s.repos["beta"]},
	}})
	for _, shared := range []string{".ticket/state", "Library/Caches/tk"} {
		if err := os.MkdirAll(filepath.Join(s.op, shared), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(s.service, shared)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(filepath.Join(s.op, shared), filepath.Join(s.service, shared)); err != nil {
			t.Fatal(err)
		}
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s.url = "http://" + ln.Addr().String()
	ln.Close()
	s.clients = filepath.Join(s.service, "clients.yaml")
	sum := sha256.Sum256([]byte(maintenanceToken))
	if err := os.WriteFile(s.clients, []byte(fmt.Sprintf("clients:\n  - name: studio\n    owner: true\n    token_sha256: %s\n", hex.EncodeToString(sum[:]))), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// file writes a ticket into the store, as a client did before the switch.
func (s *cutoverStudio) file(ns string, tk *ticket.Ticket) {
	s.t.Helper()
	tk.Priority, tk.Deps, tk.Links = 2, append([]string{}, tk.Deps...), []string{}
	tk.Created = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	if err := s.project(ns).Create(tk); err != nil {
		s.t.Fatalf("file %s/%s: %v", ns, tk.ID, err)
	}
}

func (s *cutoverStudio) project(ns string) *ticket.FileStore {
	return ticket.NewProjectFileStore(filepath.Join(s.store, "tickets", ns), ns)
}

// command is a tk process with its own HOME. Its name in the process list is
// tk, unlike tk's and adapterSession's, which are the test binary's.
func (s *cutoverStudio) command(home, dir string, args ...string) *exec.Cmd {
	cmd := exec.Command(filepath.Join(s.bin, "tk"), args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "HOME="+home)
	return cmd
}

// cutoverProcess is a tk process started here. done closes once it has been
// waited for, after which err and log are complete.
type cutoverProcess struct {
	*exec.Cmd
	log  bytes.Buffer
	done chan struct{}
	err  error
}

// start runs a tk process until stop, or the end of the test.
func (s *cutoverStudio) start(home, dir string, args ...string) *cutoverProcess {
	s.t.Helper()
	p := &cutoverProcess{Cmd: s.command(home, dir, args...), done: make(chan struct{})}
	p.Stderr = &p.log
	if err := p.Start(); err != nil {
		s.t.Fatal(err)
	}
	s.pids = append(s.pids, p.Process.Pid)
	go func() {
		p.err = p.Wait()
		close(p.done)
	}()
	s.t.Cleanup(func() {
		p.Process.Kill()
		<-p.done
	})
	return p
}

func (s *cutoverStudio) stop(p *cutoverProcess) {
	s.t.Helper()
	if err := p.Process.Signal(syscall.SIGTERM); err != nil {
		s.t.Fatal(err)
	}
	<-p.done
	if p.err != nil {
		s.t.Fatalf("%v: %v\n%s", p.Args, p.err, &p.log)
	}
}

// legacySession is an agent's `tk serve` from before the switch, on the store
// itself.
func (s *cutoverStudio) legacySession(dir string) *gomcp.ClientSession {
	s.t.Helper()
	cmd := s.command(s.op, dir, "serve")
	session, err := gomcp.NewClient(&gomcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(context.Background(), &gomcp.CommandTransport{Command: cmd}, nil)
	if err != nil {
		s.t.Fatal(err)
	}
	s.pids = append(s.pids, cmd.Process.Pid)
	s.t.Cleanup(func() { session.Close() })
	return session
}

// check runs the documented gate. Its ps lists only the processes this test
// started, so the machine's own tk processes neither fail nor hide a case.
func (s *cutoverStudio) check(clones ...string) (string, bool) {
	s.t.Helper()
	script, err := filepath.Abs("../scripts/hosted-cutover-check.sh")
	if err != nil {
		s.t.Fatal(err)
	}
	pids := make([]string, len(s.pids))
	for i, pid := range s.pids {
		pids[i] = fmt.Sprint(pid)
	}
	ps := "#!/bin/sh\nexit 0\n"
	if len(pids) > 0 {
		// ps exits 1 when every listed process has gone.
		ps = "#!/bin/sh\n[ \"$1\" = -axww ] || exit 1\nshift\n/bin/ps -ww -p " + strings.Join(pids, ",") + " \"$@\" || true\n"
	}
	bin := s.t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "ps"), []byte(ps), 0o755); err != nil {
		s.t.Fatal(err)
	}
	cmd := exec.Command("bash", append([]string{script, s.store}, clones...)...)
	cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"))
	out, err := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != 0 && code != 1 {
		s.t.Fatalf("hosted-cutover-check.sh: %v\n%s", err, out)
	}
	return string(out), err == nil
}

// blocked runs the gate and requires exactly the blockers named, each by a
// part of its line, and nothing changed in the store, the remote, the clones
// or the operator's HOME.
func (s *cutoverStudio) blocked(clones []string, want ...string) {
	s.t.Helper()
	dirs := append([]string{s.store, s.bare, s.op}, clones...)
	digest := func() string {
		var b strings.Builder
		for _, dir := range dirs {
			b.WriteString(treeDigest(s.t, dir))
		}
		return b.String()
	}
	before := digest()
	out, clear := s.check(clones...)
	if clear {
		s.t.Fatalf("the check passed, want blockers %q:\n%s", want, out)
	}
	for _, w := range want {
		if !strings.Contains(out, w) {
			s.t.Errorf("the check does not report %q:\n%s", w, out)
		}
	}
	if n := strings.Count(out, "BLOCKED: "); n != len(want) {
		s.t.Errorf("the check reports %d blockers, want %d:\n%s", n, len(want), out)
	}
	if digest() != before {
		s.t.Errorf("a refused transfer changed the store, its remote, a clone or the operator's HOME")
	}
}

func (s *cutoverStudio) clear(clones ...string) {
	s.t.Helper()
	if out, clear := s.check(clones...); !clear {
		s.t.Fatalf("the check still blocks:\n%s", out)
	}
}

// serve starts the hosted service and waits for it to own maintenance and to
// have run a full cycle.
func (s *cutoverStudio) serve() *cutoverProcess {
	s.t.Helper()
	server := s.start(s.service, s.service, "server", "--listen", strings.TrimPrefix(s.url, "http://"), "--clients", s.clients)
	eventually(s.t, "the service to answer", func() bool {
		select {
		case <-server.done:
			s.t.Fatalf("tk server exited: %v\n%s", server.err, &server.log)
		default:
		}
		resp, err := http.Get(s.url + "/healthz")
		if err == nil {
			resp.Body.Close()
		}
		return err == nil
	})
	eventually(s.t, "the service to run maintenance", func() bool {
		st := apiMaintenance(s.t, s.url)
		return st.Owner && st.HolderPID == server.Process.Pid && st.Cycles >= 2 && st.Sync.LastError == "" && st.Journal.LastCycle != nil
	})
	return server
}

// switchClient points a HOME at the service. A central_root it still has stays
// in its config, as it does on a machine that is switched.
func (s *cutoverStudio) switchClient(home, centralRoot string, repos map[string]string) {
	s.t.Helper()
	cfg := project.Config{CentralRoot: centralRoot, Server: s.url, Projects: map[string]project.ProjectConfig{}}
	for ns, dir := range repos {
		cfg.Projects[ns] = project.ProjectConfig{Path: dir}
	}
	writeClientConfig(s.t, home, cfg)
	if err := os.WriteFile(filepath.Join(home, ".ticket", "server-token"), []byte(maintenanceToken), 0o600); err != nil {
		s.t.Fatal(err)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// conflictSteps are the command blocks of the runbook's conflict recovery, so
// the tests run what the operator is told to run.
func conflictSteps(t *testing.T) (unstash, commit, rebase, resolve, register string) {
	t.Helper()
	doc, err := os.ReadFile("../docs/rollout-hosted-tk.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, _ := strings.Cut(string(doc), "### An edit conflicts\n")
	section, _, _ = strings.Cut(section, "\n### ")
	var blocks []string
	for {
		_, rest, found := strings.Cut(section, "```bash\n")
		if !found {
			break
		}
		var block string
		block, section, _ = strings.Cut(rest, "```")
		blocks = append(blocks, block)
	}
	if len(blocks) != 5 {
		t.Fatalf("the conflict recovery has %d command blocks, want 5: %q", len(blocks), blocks)
	}
	return blocks[0], blocks[1], blocks[2], blocks[3], blocks[4]
}

// step runs one of the runbook's blocks in dir.
func step(dir, evidence, block string, env ...string) (string, error) {
	cmd := exec.Command("bash", "-c", block)
	cmd.Dir = dir
	cmd.Env = append(append(os.Environ(), "EVIDENCE="+evidence), env...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// savedEdits is every commit the recovery saved, having listed exactly the
// files named.
func savedEdits(t *testing.T, evidence string, files ...string) string {
	t.Helper()
	listed, err := os.ReadFile(filepath.Join(evidence, "replayed-files"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Fields(string(listed)); !slices.Equal(got, files) {
		t.Errorf("replayed-files lists %q, want %q", got, files)
	}
	var saved strings.Builder
	patches, _ := filepath.Glob(filepath.Join(evidence, "replayed-*.patch"))
	for _, patch := range patches {
		b, err := os.ReadFile(patch)
		if err != nil {
			t.Fatal(err)
		}
		saved.Write(b)
	}
	return saved.String()
}

// TestHostedCutoverConflictWithoutCatalog runs the conflict recovery in a store
// that has no catalog.yaml, where naming it to git add is an error. The one
// commit replayed holds nothing but the dropped change. A second registration is
// still uncommitted when sync's rebase --autostash pulls the other side's, which
// leaves the conflict with no rebase to continue and the edits in a stash.
func TestHostedCutoverConflictWithoutCatalog(t *testing.T) {
	store, bare := syncedStore(t)
	const studios = "projects:\n    gamma:\n        store: central\n"
	pushFromOtherClone(t, bare, "config.yaml", studios)
	config := filepath.Join(store, "config.yaml")
	if err := os.WriteFile(config, []byte("projects:\n    delta:\n        store: central\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, store, "fetch", "-q")
	evidence := t.TempDir()
	unstash, commit, rebase, resolve, _ := conflictSteps(t)
	if out, err := step(store, evidence, commit); err != nil {
		t.Fatalf("committing with no catalog.yaml: %v\n%s", err, out)
	}
	if out, err := step(store, "", rebase); err == nil || exists(filepath.Join(store, ".git", "rebase-merge")) {
		t.Fatalf("the rebase started with EVIDENCE unset: %v\n%s", err, out)
	}
	if out, err := step(store, evidence, rebase); err == nil {
		t.Fatalf("two registrations rebased without a conflict:\n%s", out)
	}
	// With nowhere to save what it drops, no step drops anything or goes on:
	// EVIDENCE unset, not a directory, or unable to take the list of files.
	unlisted := t.TempDir()
	if err := os.Mkdir(filepath.Join(unlisted, "replayed-files"), 0o755); err != nil {
		t.Fatal(err)
	}
	unsaved := func(steps ...string) {
		t.Helper()
		state := func() string {
			return git(t, store, "ls-files", "-u") + git(t, store, "rev-parse", "HEAD") + git(t, store, "stash", "list") + git(t, store, "status", "--porcelain")
		}
		before := state()
		for _, block := range steps {
			for _, evidence := range []string{"", filepath.Join(config, "evidence"), unlisted} {
				if out, err := step(store, evidence, block); err == nil {
					t.Errorf("EVIDENCE=%q: a step that could not save succeeded:\n%s\n%s", evidence, block, out)
				}
			}
		}
		if after := state(); after != before {
			t.Fatalf("a step that could not save went on:\n--- before\n%s\n--- after\n%s", before, after)
		}
	}
	unsaved(resolve)
	if out, err := step(store, evidence, resolve); err != nil {
		t.Fatalf("the rebase did not finish: %v\n%s", err, out)
	}
	if saved := savedEdits(t, evidence, "config.yaml"); !strings.Contains(saved, "+    delta:") {
		t.Errorf("the saved commit does not show the dropped registration:\n%s", saved)
	}
	if got, _ := os.ReadFile(config); string(got) != studios {
		t.Errorf("config.yaml = %q, want Studio's", got)
	}
	if got := git(t, store, "status", "--porcelain"); got != "" || git(t, store, "rev-parse", "HEAD") != git(t, bare, "rev-parse", "HEAD") {
		t.Errorf("the store is not at the remote's revision and clean: %q", got)
	}

	const newer = studios + "    kappa:\n        store: central\n"
	pushFromOtherClone(t, bare, "config.yaml", newer)
	if err := os.WriteFile(config, []byte(studios+"    lambda:\n        store: central\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	seed := filepath.Join(store, "tickets", "proj", "seed.md")
	if err := os.WriteFile(seed, ticketFile("seed", "Seed", "Edited beside the registration."), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, store, "fetch", "-q")
	runGit(t, store, "rebase", "--autostash", "@{u}")
	if got := git(t, store, "diff", "--name-only", "--diff-filter=U"); got != "config.yaml" {
		t.Fatalf("the autostash left %q unmerged, want config.yaml", got)
	}
	// Nor does the commit take the files the first step left unmerged.
	unsaved(unstash, commit)
	evidence = t.TempDir()
	for _, block := range []string{unstash, commit, rebase} {
		if out, err := step(store, evidence, block); err != nil {
			t.Fatalf("recovering a conflicting autostash: %v\n%s\n%s", err, block, out)
		}
	}
	if saved := savedEdits(t, evidence, "config.yaml"); !strings.Contains(saved, "+    lambda:") {
		t.Errorf("the saved stash does not show the dropped registration:\n%s", saved)
	}
	if got := git(t, store, "show", "HEAD:config.yaml"); got != strings.TrimSpace(newer) {
		t.Errorf("config.yaml = %q, want Studio's", got)
	}
	if !strings.Contains(git(t, store, "show", "HEAD:tickets/proj/seed.md"), "Edited beside the registration.") {
		t.Errorf("the edit beside the dropped registration was lost")
	}
	if got := git(t, store, "status", "--porcelain") + git(t, store, "stash", "list"); got != "" {
		t.Errorf("the recovery left %q", got)
	}
}

// TestHostedCutoverRehearsal takes a store in daily use through the documented
// transfer. The gate refuses it while edits are uncommitted, unpushed or in
// conflict and while another process can write, a watcher the maintenance lock
// does not see among them. A service stopped before the clients switch leaves
// the store as it was, and the transfer is made again. Every edit, note, claim,
// relationship and landing is then on the service once.
func TestHostedCutoverRehearsal(t *testing.T) {
	s := newCutoverStudio(t)
	alpha := s.repos["alpha"]

	// Relationships across projects and into Root.
	s.file("alpha", &ticket.Ticket{ID: "epic-a001", Title: "Alpha epic", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	s.file("beta", &ticket.Ticket{ID: "leaf-b001", Title: "Beta member of alpha's epic", Type: ticket.TypeFeature, Status: ticket.StatusOpen, Parent: "alpha/epic-a001"})
	s.file(project.RootNamespace, &ticket.Ticket{ID: "plan-r001", Title: "Root epic", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	s.file("alpha", &ticket.Ticket{ID: "leaf-a002", Title: "Alpha member of Root's epic", Type: ticket.TypeFeature, Status: ticket.StatusOpen, Parent: "_root/plan-r001", Deps: []string{"beta/leaf-b001"}})
	s.file("alpha", &ticket.Ticket{ID: "land-a003", Title: "Landed before the switch", Type: ticket.TypeFeature, Status: ticket.StatusReady})
	commitClosing(t, alpha, "land-a003")
	runGit(t, alpha, "push", "-q")
	ok(t, s.op, alpha, "claim", "leaf-a002", "--owner", "session-41", "--ttl", "2h")
	ok(t, s.op, alpha, "watch", "run", "--once")
	if tk, _ := s.project("alpha").Get("land-a003"); tk.Status != ticket.StatusDone || landingNotes(tk) != 1 {
		t.Fatalf("the historical commit did not land: %+v", tk)
	}
	ok(t, s.op, alpha, "sync")

	// A second clone of the store, as another machine or a cloud session has.
	other, clone := t.TempDir(), t.TempDir()
	runGit(t, clone, "clone", "-q", s.bare, ".")
	runGit(t, clone, "config", "user.email", "other@test.com")
	runGit(t, clone, "config", "user.name", "other")
	writeClientConfig(t, other, project.Config{CentralRoot: clone, Projects: map[string]project.ProjectConfig{"alpha": {Path: alpha}}})

	// Each side registers a project the other has not seen, which changes
	// config.yaml and catalog.yaml: Studio now, the clone below.
	gamma, delta := checkout(t, "studio gamma"), checkout(t, "clone delta")
	ok(t, s.op, gamma, "init", "--yes", "--project", "gamma")
	ok(t, s.op, alpha, "sync")

	// The old writers: an agent's session, and a watcher whose lock is not
	// this machine's maintenance lock. tk 8.15.0 takes none at all, so either
	// way the lock says nothing about it. Both run one cycle and then idle.
	cfg, err := os.ReadFile(filepath.Join(s.op, ".ticket", "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	idle := bytes.Replace(cfg, []byte("sync_interval: 200ms"), []byte("sync_interval: 1h"), 1)
	if err := os.WriteFile(filepath.Join(s.op, ".ticket", "config.yaml"), idle, 0o644); err != nil {
		t.Fatal(err)
	}
	legacy := t.TempDir()
	writeClientConfig(t, legacy, project.Config{CentralRoot: s.store, Projects: map[string]project.ProjectConfig{"alpha": {Path: alpha}}})
	// One starts after the other's cycle: neither waits for the other's git, and
	// two at once can fail on the index lock.
	os.Remove(filepath.Join(s.op, ".ticket", "state", "maintenance-sync.json"))
	agent := s.legacySession(alpha)
	eventually(t, "the agent session's cycle", func() bool {
		return exists(filepath.Join(s.op, ".ticket", "state", "maintenance-sync.json"))
	})
	watcher := s.start(legacy, legacy, "watch", "run", "--interval=1h")
	eventually(t, "the unseen watcher's cycle", func() bool {
		entries, _ := journal.ReadEntriesFromPath(filepath.Join(legacy, ".ticket", "state", "alpha", "commits.jsonl"))
		return len(entries) == 1
	})

	// Edits nobody has shared yet: one in the store, one committed in the
	// clone, and one ticket changed on both sides.
	rolloutOK(t, agent, "ticket_add_note", map[string]any{"id": "alpha/leaf-a002", "text": "pending in the store"})
	rolloutOK(t, agent, "ticket_edit", map[string]any{"id": "beta/leaf-b001", "title": "Titled on Studio"})
	ok(t, other, alpha, "--project", "alpha", "create", "Filed in the clone")
	ok(t, other, alpha, "--project", "beta", "edit", "leaf-b001", "--title", "Titled in the clone")
	runGit(t, clone, "add", "tickets")
	runGit(t, clone, "commit", "-q", "-m", "tk: sync tickets")
	ok(t, other, delta, "init", "--yes", "--project", "delta")
	ok(t, other, delta, "create", "Filed in the clone's own project")
	ok(t, other, alpha, "--project", "alpha", "add-note", "leaf-a002", "pending in the clone")
	// Unrelated to that note, and in one commit with it once the clone commits.
	ok(t, other, alpha, "--project", "alpha", "create", "Filed beside the note")
	ok(t, other, alpha, "--project", "alpha", "edit", "epic-a001", "--title", "Alpha epic, retitled in the clone")

	agentPID, watcherPID := s.pids[0], watcher.Process.Pid
	unpushed := clone + ": " + git(t, clone, "branch", "--show-current") + " has commits"
	s.blocked([]string{clone},
		s.store+": 2 uncommitted path(s)",
		clone+": 7 uncommitted path(s)",
		unpushed,
		fmt.Sprintf("pid %d ", agentPID), fmt.Sprintf("pid %d ", watcherPID))

	// Drain. The agent's session ends, and the store's edits go out. The clone
	// cannot rebase its title over Studio's, so its sync stops, and the gate
	// with it.
	agent.Close()
	ok(t, s.op, alpha, "sync")
	if r := tk(t, other, alpha, nil, "sync"); !strings.Contains(r.stderr, "sync blocked") {
		t.Fatalf("the clone's sync over a conflicting edit: %+v", r)
	}
	s.blocked([]string{clone},
		clone+": sync is blocked",
		clone+": 7 uncommitted path(s)",
		unpushed,
		fmt.Sprintf("pid %d ", watcherPID))

	// The operator follows the runbook. Studio's copy of each contested file is
	// kept, and the rest of the commit it was in stays.
	evidence := t.TempDir()
	_, commit, rebase, resolve, register := conflictSteps(t)
	if out, err := step(clone, evidence, commit); err != nil {
		t.Fatalf("committing what the clone holds: %v\n%s", err, out)
	}
	if out, err := step(clone, evidence, rebase); err == nil {
		t.Fatalf("the clone rebased over a conflicting title:\n%s", out)
	}
	s.blocked([]string{clone},
		clone+": a git operation is unfinished (rebase-merge)",
		clone+": sync is blocked",
		clone+": 2 uncommitted path(s)",
		unpushed,
		fmt.Sprintf("pid %d ", watcherPID))
	if out, err := step(clone, evidence, resolve); err == nil {
		t.Fatalf("two notes appended to one ticket merged without a conflict:\n%s", out)
	}
	if out, err := step(clone, evidence, resolve); err != nil {
		t.Fatalf("the rebase did not finish: %v\n%s", err, out)
	}
	saved := savedEdits(t, evidence, "tickets/beta/leaf-b001.md", "catalog.yaml", "config.yaml", "tickets/alpha/leaf-a002.md")
	for _, dropped := range []string{"# Titled in the clone", "pending in the clone", "+    delta:", "+  delta:"} {
		if !strings.Contains(saved, dropped) {
			t.Errorf("the saved commits do not show %q:\n%s", dropped, saved)
		}
	}
	// What was dropped is entered again, the registration first. The title is
	// not: Studio's stands.
	register = strings.NewReplacer("<checkout>", delta, "<name>", "delta").Replace(register)
	if out, err := step(clone, evidence, register, "HOME="+other, "PATH="+s.bin+":"+os.Getenv("PATH")); err != nil {
		t.Fatalf("registering delta again: %v\n%s", err, out)
	}
	ok(t, other, alpha, "--project", "alpha", "add-note", "leaf-a002", "pending in the clone")
	ok(t, other, alpha, "sync")

	// The clone's edits are on the remote and not in the store yet, and the
	// watcher still runs.
	s.blocked([]string{clone}, s.store+": HEAD is not the remote's", fmt.Sprintf("pid %d ", watcherPID))
	ok(t, s.op, alpha, "sync")
	s.blocked([]string{clone}, fmt.Sprintf("pid %d ", watcherPID))
	s.stop(watcher)
	if !strings.Contains(watcher.log.String(), "watch stopping") {
		t.Fatalf("the watcher did not stop cleanly:\n%s", &watcher.log)
	}
	s.clear(clone)

	// A ticket nobody has committed blocks also where git is told to leave
	// untracked files out of its status.
	runGit(t, clone, "config", "status.showUntrackedFiles", "no")
	ok(t, other, alpha, "--project", "alpha", "create", "Filed untracked")
	s.blocked([]string{clone}, clone+": 1 uncommitted path(s)")
	ok(t, other, alpha, "sync")
	ok(t, s.op, alpha, "sync")
	s.clear(clone)

	// The state the transfer has to preserve, read as clients read it.
	files := ticketFiles(t, s.store)
	head := git(t, s.store, "rev-parse", "HEAD")
	journalled, err := os.ReadFile(filepath.Join(s.op, ".ticket", "state", "alpha", "commits.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	reads := [][]string{{"query", "--all-projects"}, {"ls", "--all-projects", "--all"}, {"show", "leaf-a002"}, {"show", "epic-a001"}, {"frontier", "--json"}}
	before := map[string]string{}
	for _, args := range reads {
		before[strings.Join(args, " ")] = ok(t, s.op, alpha, args...)
	}

	// The service starts and is stopped before any client is switched: the old
	// arrangement is intact, and the gate passes again for the next attempt.
	// Stopping the service during a fetch can leave a sync-blocked marker, which
	// the next sync clears.
	s.stop(s.serve())
	assertSameTree(t, "service started and stopped", files, ticketFiles(t, s.store))
	ok(t, s.op, alpha, "sync")
	s.clear(clone)
	server := s.serve()

	// From here the operator's config names the service. The store's path is
	// still in it, and none of the old commands reaches the store.
	s.switchClient(s.op, s.store, s.repos)
	for _, args := range reads {
		got, want := ok(t, s.op, alpha, args...), before[strings.Join(args, " ")]
		if args[0] == "show" {
			got, want = squeezeBlankLines(got), squeezeBlankLines(want)
		}
		if got != want {
			t.Errorf("tk %s differs after the transfer:\n--- before\n%s\n--- after\n%s", strings.Join(args, " "), want, got)
		}
	}
	for _, args := range [][]string{{"sync"}, {"watch", "run", "--once"}, {"watch", "start"}, {"server", "--listen", "127.0.0.1:0", "--clients", s.clients}} {
		if r := tk(t, s.op, alpha, nil, args...); r.code == 0 || !strings.Contains(r.stderr, "does not run in hosted mode") {
			t.Errorf("tk %s on a switched machine exited %d: %s", strings.Join(args, " "), r.code, r.stderr)
		}
	}

	// Several cycles on, nothing was rewritten or landed again.
	cycles := apiMaintenance(t, s.url).Cycles
	eventually(t, "more cycles", func() bool { return apiMaintenance(t, s.url).Cycles >= cycles+3 })
	if st := apiMaintenance(t, s.url); st.HolderPID != server.Process.Pid || st.Sync.LastError != "" {
		t.Errorf("maintenance after the transfer = %+v, want the service's, clean", st)
	}
	assertSameTree(t, "transfer", files, ticketFiles(t, s.store))
	if after, _ := os.ReadFile(filepath.Join(s.op, ".ticket", "state", "alpha", "commits.jsonl")); !bytes.Equal(after, journalled) {
		t.Errorf("the journal changed over the transfer:\n--- before\n%s\n--- after\n%s", journalled, after)
	}
	if got := git(t, s.store, "rev-parse", "HEAD"); got != head || git(t, s.bare, "rev-parse", "HEAD") != head {
		t.Errorf("store HEAD = %s, remote %s, want %s on both", got, git(t, s.bare, "rev-parse", "HEAD"), head)
	}

	// Each side's work is there once.
	leaf, err := s.project("alpha").Get("leaf-a002")
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	for _, n := range leaf.Notes {
		notes = append(notes, n.Text)
	}
	slices.Sort(notes)
	if !slices.Equal(notes, []string{"pending in the clone", "pending in the store"}) {
		t.Errorf("leaf-a002's notes = %q, want the store's and the clone's once each", notes)
	}
	if c := ticket.ClaimOf(leaf); c == nil || !c.LiveAt(time.Now()) || c.Owner != "session-41" {
		t.Errorf("leaf-a002's claim = %+v, want session-41's, live", c)
	}
	if leaf.Parent != "_root/plan-r001" || !slices.Equal(leaf.Deps, []string{"beta/leaf-b001"}) {
		t.Errorf("leaf-a002 has parent %q and deps %q", leaf.Parent, leaf.Deps)
	}
	if tk, _ := s.project("beta").Get("leaf-b001"); tk.Title != "Titled on Studio" || tk.Parent != "alpha/epic-a001" {
		t.Errorf("leaf-b001 is titled %q under %q", tk.Title, tk.Parent)
	}
	for _, title := range []string{"Filed in the clone", "Filed beside the note", "Filed untracked", "Filed in the clone's own project", "Alpha epic, retitled in the clone"} {
		if n := strings.Count(before["query --all-projects"], `"title":"`+title+`"`); n != 1 {
			t.Errorf("%q, from the clone, is listed %d times", title, n)
		}
	}
	shared, err := project.LoadFor(s.store)
	if err != nil {
		t.Fatal(err)
	}
	catalog, err := ticket.LoadCatalog(s.store)
	if err != nil {
		t.Fatal(err)
	}
	for _, ns := range []string{"alpha", "beta", "gamma", "delta"} {
		if _, ok := catalog.Namespaces[ns]; !ok || !project.CentralRegistered(shared, ns) {
			t.Errorf("%s is no longer registered and catalogued", ns)
		}
	}
	if tk, _ := s.project("alpha").Get("land-a003"); tk.Status != ticket.StatusDone || landingNotes(tk) != 1 {
		t.Errorf("land-a003 is %s with %d landing notes, want done with one", tk.Status, landingNotes(tk))
	}

	// The service writes on from the old history: a client's edit is the next
	// commit after it, on the store's branch and its remote.
	ok(t, s.op, alpha, "add-note", "leaf-a002", "first note through the service")
	eventually(t, "the service to push the note", func() bool {
		remote, _ := execCommand("git", "-C", s.bare, "show", "HEAD:tickets/alpha/leaf-a002.md")
		return strings.Count(remote, "first note through the service") == 1
	})
	if got := git(t, s.bare, "rev-parse", "HEAD~1"); got != head {
		t.Errorf("the service's first commit follows %s, want %s", got, head)
	}
}

// cutoverClient is one connected client: how it reads a ticket, and the
// snapshot token of the reading where it is told one.
type cutoverClient struct {
	name string
	read func(id string) (remoteTicket, error)
	snap func() string
	// write adds a note, answering whatever the client was told.
	write func(id, text string) error
	// reopen starts the client's session again, where it has one.
	reopen func()
}

func sessionCall(s *gomcp.ClientSession, name string, args map[string]any) (string, error) {
	res, err := s.CallTool(context.Background(), &gomcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", err
	}
	text := res.Content[0].(*gomcp.TextContent).Text
	if res.IsError {
		return "", errors.New(text)
	}
	return text, nil
}

// sessionClient is a client that holds an MCP session, opened by open.
func sessionClient(t *testing.T, name string, open func() *gomcp.ClientSession) *cutoverClient {
	s := open()
	return &cutoverClient{
		name: name,
		read: func(id string) (remoteTicket, error) {
			var r remoteTicket
			text, err := sessionCall(s, "ticket_show", map[string]any{"id": id, "notes_limit": 0})
			if err != nil {
				return r, err
			}
			return r, json.Unmarshal([]byte(text), &r)
		},
		snap: func() string {
			var r struct {
				Snapshot string `json:"snapshot"`
			}
			toolObject(t, s, "ticket_list", map[string]any{"all_projects": true}, &r)
			return r.Snapshot
		},
		write: func(id, text string) error {
			_, err := sessionCall(s, "ticket_add_note", map[string]any{"id": id, "text": text})
			return err
		},
		reopen: func() {
			s.Close()
			s = open()
		},
	}
}

// cliClient is tk run as a command on the machine whose HOME is home.
func cliClient(t *testing.T, name, home, dir string) *cutoverClient {
	run := func(args ...string) (string, error) {
		r := tk(t, home, dir, nil, args...)
		if r.code != 0 {
			return "", errors.New(r.stderr)
		}
		return r.stdout, nil
	}
	return &cutoverClient{
		name: name,
		read: func(id string) (remoteTicket, error) {
			out, err := run("query", "--all-projects")
			if err != nil {
				return remoteTicket{}, err
			}
			for _, line := range strings.Split(trimNL(out), "\n") {
				var r remoteTicket
				if err := json.Unmarshal([]byte(line), &r); err != nil {
					return r, err
				}
				if r.ID == id {
					return r, nil
				}
			}
			return remoteTicket{}, fmt.Errorf("%s is not listed", id)
		},
		write: func(id, text string) error {
			_, err := run("add-note", id, text)
			return err
		},
	}
}

// TestHostedCutoverRecovery runs five clients of the switched service at once:
// a stdio adapter and the CLI on Studio, both on a second machine that still
// has an old clone, and an agent on /mcp. One change and one pushed commit
// reach all of them, with one landing and one maintenance owner, again after
// the service restarts. While the service is down every write fails and no
// store, clone or HOME changes, and nothing written then appears later.
func TestHostedCutoverRecovery(t *testing.T) {
	s := newCutoverStudio(t)
	alpha := s.repos["alpha"]
	s.file("alpha", &ticket.Ticket{ID: "leaf-a001", Title: "Changed once", Type: ticket.TypeFeature, Status: ticket.StatusReady})
	s.file("alpha", &ticket.Ticket{ID: "land-a002", Title: "Landed by one push", Type: ticket.TypeFeature, Status: ticket.StatusReady})
	ok(t, s.op, alpha, "sync")
	s.clear()
	server := s.serve()
	s.switchClient(s.op, s.store, s.repos)

	// The second machine: its own checkout, and its old clone still named as
	// central_root.
	laptop, laptopAlpha, clone := t.TempDir(), t.TempDir(), t.TempDir()
	runGit(t, laptopAlpha, "clone", "-q", git(t, alpha, "remote", "get-url", "origin"), ".")
	runGit(t, laptopAlpha, "config", "user.email", "laptop@test.com")
	runGit(t, laptopAlpha, "config", "user.name", "laptop")
	runGit(t, clone, "clone", "-q", s.bare, ".")
	s.switchClient(laptop, clone, map[string]string{"alpha": laptopAlpha})
	cloneBefore := treeDigest(t, clone)

	adapter := func(home, dir string) func() *gomcp.ClientSession {
		return func() *gomcp.ClientSession {
			session, _ := adapterSession(t, home, dir)
			return session
		}
	}
	clients := []*cutoverClient{
		cliClient(t, "the CLI on Studio", s.op, alpha),
		sessionClient(t, "tk serve on Studio", adapter(s.op, alpha)),
		cliClient(t, "the CLI on the second machine", laptop, laptopAlpha),
		sessionClient(t, "tk serve on the second machine", adapter(laptop, laptopAlpha)),
		sessionClient(t, "an agent on /mcp", func() *gomcp.ClientSession {
			session, err := gomcp.NewClient(&gomcp.Implementation{Name: "remote-agent", Version: "1"}, nil).Connect(context.Background(), &gomcp.StreamableClientTransport{
				Endpoint: s.url + "/mcp", HTTPClient: &http.Client{Transport: bearer{token: maintenanceToken}}, DisableStandaloneSSE: true,
			}, nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { session.Close() })
			return session
		}),
	}
	// agree requires every client to read the change and the one landing, and
	// every one told a snapshot token to be told the service's.
	const change = "changed by the second machine"
	agree := func(when string) {
		t.Helper()
		var status struct {
			Snapshot string `json:"snapshot"`
			Complete bool   `json:"complete"`
		}
		apiCall(t, http.MethodGet, s.url+"/api/status", nil, &status)
		if !status.Complete {
			t.Errorf("%s: the service's snapshot is incomplete", when)
		}
		for _, c := range clients {
			leaf, err := c.read("alpha/leaf-a001")
			if err != nil {
				t.Fatalf("%s: %s: %v", when, c.name, err)
			}
			if len(leaf.Notes) != 1 || leaf.Notes[0].Text != change {
				t.Errorf("%s: %s reads leaf-a001's notes as %+v, want the change once", when, c.name, leaf.Notes)
			}
			landed, err := c.read("alpha/land-a002")
			if err != nil {
				t.Fatalf("%s: %s: %v", when, c.name, err)
			}
			if landed.Status != string(ticket.StatusDone) || len(landed.Notes) != 1 || !strings.HasPrefix(landed.Notes[0].Text, "auto-closed by commit") {
				t.Errorf("%s: %s reads land-a002 as %s with notes %+v, want done with one landing", when, c.name, landed.Status, landed.Notes)
			}
			if c.snap != nil {
				if got := c.snap(); got != status.Snapshot {
					t.Errorf("%s: %s is at snapshot %s, the service at %s", when, c.name, got, status.Snapshot)
				}
			}
		}
		entries, err := journal.ReadEntriesFromPath(filepath.Join(s.op, ".ticket", "state", "alpha", "commits.jsonl"))
		if err != nil || len(entries) != 1 {
			t.Errorf("%s: the journal holds %+v (%v), want the pushed commit once", when, entries, err)
		}
	}
	// owned requires the service to be the one maintenance owner, by its own
	// account and by the lock's.
	owned := func(when string, server *cutoverProcess) {
		t.Helper()
		pid := server.Process.Pid
		held, _ := os.ReadFile(filepath.Join(s.op, ".ticket", "state", "maintenance.lock"))
		if st := apiMaintenance(t, s.url); !st.Owner || st.HolderPID != pid || trimNL(string(held)) != fmt.Sprint(pid) || st.Sync.LastError != "" {
			t.Errorf("%s: maintenance = %+v with the lock naming %q, want pid %d", when, st, held, pid)
		}
	}

	if err := clients[2].write("alpha/leaf-a001", change); err != nil {
		t.Fatal(err)
	}
	commitClosing(t, laptopAlpha, "land-a002")
	runGit(t, laptopAlpha, "push", "-q")
	eventually(t, "the push to land", func() bool {
		tk, err := s.project("alpha").Get("land-a002")
		return err == nil && tk.Status == ticket.StatusDone
	})
	cycles := apiMaintenance(t, s.url).Cycles
	eventually(t, "cycles after the landing", func() bool { return apiMaintenance(t, s.url).Cycles >= cycles+3 })
	agree("after the push")
	owned("after the push", server)

	// A restart. The service holds MCP sessions in memory, so one opened before
	// it either answers with the current graph or has to be opened again
	// (ticket/reopen-hosted-tk-4085); it never answers with the old one.
	s.stop(server)
	server = s.serve()
	reopened := 0
	for _, c := range clients {
		if _, err := c.read("alpha/leaf-a001"); err != nil {
			if c.reopen == nil {
				t.Fatalf("%s after a restart: %v", c.name, err)
			}
			t.Logf("%s needed a new session after the restart: %v", c.name, err)
			c.reopen()
			reopened++
		}
	}
	t.Logf("%d of %d clients needed a new session", reopened, len(clients))
	agree("after a restart")
	owned("after a restart", server)

	// The outage.
	s.stop(server)
	dirs := []string{s.store, s.bare, s.op, laptop, clone}
	var before []string
	for _, dir := range dirs {
		before = append(before, treeDigest(t, dir))
	}
	const lost = "written while the service was down"
	for _, c := range clients {
		if err := c.write("alpha/leaf-a001", lost); err == nil {
			t.Errorf("%s: a write with the service down succeeded", c.name)
		}
	}
	for _, m := range []struct{ home, dir string }{{s.op, alpha}, {laptop, laptopAlpha}} {
		for _, args := range [][]string{
			{"create", lost}, {"edit", "leaf-a001", "--title", lost}, {"dep", "leaf-a001", "land-a002"},
			{"land", "leaf-a001", "--commit", "0123456789abcdef0123456789abcdef01234567"},
			{"claim", "leaf-a001", "--owner", "x"}, {"release", "leaf-a001", "--owner", "x"}, {"serve"},
		} {
			if r := tk(t, m.home, m.dir, nil, args...); r.code == 0 || !strings.Contains(r.stderr, "tk server "+s.url+" is unreachable") {
				t.Errorf("tk %s with the service down exited %d: %s", strings.Join(args, " "), r.code, r.stderr)
			}
		}
		for _, args := range [][]string{{"sync"}, {"watch", "run", "--once"}, {"watch", "start"}} {
			if r := tk(t, m.home, m.dir, nil, args...); r.code == 0 || !strings.Contains(r.stderr, "does not run in hosted mode") {
				t.Errorf("tk %s with the service down exited %d: %s", strings.Join(args, " "), r.code, r.stderr)
			}
		}
	}
	for i, dir := range dirs {
		if treeDigest(t, dir) != before[i] {
			t.Errorf("%s changed while the service was down", dir)
		}
	}

	server = s.serve()
	for _, c := range clients {
		if c.reopen != nil {
			c.reopen()
		}
	}
	agree("after the outage")
	owned("after the outage", server)
	var graph map[string]any
	apiCall(t, http.MethodGet, s.url+"/api/graph?full=true", nil, &graph)
	if strings.Contains(fmt.Sprint(graph), lost) {
		t.Error("a write made while the service was down appeared once it was back")
	}
	if got := treeDigest(t, clone); got != cloneBefore {
		t.Errorf("the second machine's old clone changed:\n--- before\n%s\n--- after\n%s", cloneBefore, got)
	}
}
