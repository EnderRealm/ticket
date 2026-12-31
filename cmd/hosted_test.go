package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/internal/server"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"gopkg.in/yaml.v3"
)

// The hosted-mode tests run the CLI as its own process — a client machine with
// its own HOME, config and checkouts — against a real tk server in this one,
// serving a store that lives elsewhere. The service host also has its own HOME
// and checkouts, so a local tk run there against the same store is the oracle
// the hosted output is held to, and a file written in the wrong checkout shows.

// TestHostedCLIHelper is the client process: it runs tk with the arguments
// after "--", as the machine whose HOME TK_HOSTED_HOME names.
func TestHostedCLIHelper(t *testing.T) {
	if os.Getenv("TK_HOSTED_CLI_HELPER") != "1" {
		return
	}
	// TestMain isolates HOME for every test process; this one is the client's.
	os.Setenv("HOME", os.Getenv("TK_HOSTED_HOME"))
	rootCmd.SetArgs(os.Args[slices.Index(os.Args, "--")+1:])
	Execute()
	os.Exit(0)
}

type hostedFixture struct {
	t *testing.T
	// The service host: its HOME (config naming the central root), the
	// central root the server serves, and its own checkouts.
	serviceHome string
	root        string
	serviceRepo map[string]string
	url         string
	// The running tk server: the clients it admits, and what stops it.
	clients *server.Clients
	stop    func()
	// What the next start reports as the machine's sync and journal loops; nil
	// is a server that runs none.
	maintenance func() (func() server.MaintenanceStatus, error)
	// The options the next start serves with.
	options []server.Option
}

// tkRun is one CLI process's outcome.
type tkRun struct {
	stdout, stderr string
	code           int
}

// newHostedFixture starts a tk server over a fresh store holding alpha and
// beta, registered on the service host with checkouts there, and Root.
// Clients alice (the owner) and bob are admitted.
func newHostedFixture(t *testing.T) *hostedFixture {
	t.Helper()
	f := &hostedFixture{t: t, serviceHome: t.TempDir(), root: t.TempDir(), serviceRepo: map[string]string{}}
	t.Setenv("HOME", f.serviceHome)
	t.Setenv(project.StoreRootEnv, "")
	os.Unsetenv(project.StoreRootEnv)
	t.Setenv("TMPDIR", t.TempDir())

	cfg := project.Config{CentralRoot: f.root, VerifyAllow: []string{"touch", "cat", "sh", "chmod"}, Projects: map[string]project.ProjectConfig{}}
	for _, ns := range []string{"alpha", "beta"} {
		f.serviceRepo[ns] = checkout(t, "service "+ns)
		cfg.Projects[ns] = project.ProjectConfig{Path: f.serviceRepo[ns], Store: "central"}
		if err := os.MkdirAll(filepath.Join(f.root, "tickets", ns), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ticket.CatalogPath(f.root), []byte("required_features: [root-namespace, cross-project-parents]\nnamespaces:\n  _root: {kind: root}\n  alpha: {kind: project}\n  beta: {kind: project}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(f.root, "tickets", project.RootNamespace), 0o755); err != nil {
		t.Fatal(err)
	}

	clients := filepath.Join(t.TempDir(), "clients.yaml")
	var b strings.Builder
	b.WriteString("clients:\n")
	for _, c := range []struct {
		name  string
		owner bool
	}{{"alice", true}, {"bob", false}} {
		sum := sha256.Sum256([]byte(c.name + "-token"))
		fmt.Fprintf(&b, "  - name: %s\n    owner: %t\n    token_sha256: %s\n", c.name, c.owner, hex.EncodeToString(sum[:]))
	}
	if err := os.WriteFile(clients, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	cl, err := server.LoadClients(clients)
	if err != nil {
		t.Fatal(err)
	}
	f.clients = cl
	log.SetOutput(io.Discard)
	t.Cleanup(func() {
		f.stop()
		log.SetOutput(os.Stderr)
	})
	f.start("127.0.0.1:0")
	return f
}

// start serves the store at addr from a tk server with no memory of an
// earlier one, as a new process has none.
func (f *hostedFixture) start(addr string) {
	f.t.Helper()
	f.stop = func() {}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		f.t.Fatal(err)
	}
	f.url = "http://" + ln.Addr().String()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	live := ticket.NewLive(ticket.NewMultiStore(filepath.Join(f.root, "tickets")))
	go func() { done <- server.Serve(ctx, live, f.root, f.clients, ln, f.maintenance, "test", f.options...) }()
	f.stop = func() {
		cancel()
		<-done
	}
}

// restart stops the tk server and starts another at the same URL.
func (f *hostedFixture) restart() {
	f.t.Helper()
	f.stop()
	f.start(strings.TrimPrefix(f.url, "http://"))
}

// checkout is a git repository whose checkout.txt says whose it is.
func checkout(t *testing.T, whose string) string {
	t.Helper()
	dir := t.TempDir()
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		dir = resolved
	}
	runGit(t, dir, "init", "-q")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "test")
	if err := os.WriteFile(filepath.Join(dir, "checkout.txt"), []byte(whose+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(t, dir, "add", "checkout.txt")
	runGit(t, dir, "commit", "-q", "-m", "checkout")
	return dir
}

// store is the service host's store for a namespace, for seeding tickets.
func (f *hostedFixture) store(ns string) *ticket.FileStore {
	return ticket.NewProjectFileStore(filepath.Join(f.root, "tickets", ns), ns)
}

func (f *hostedFixture) seed(ns string, tk *ticket.Ticket) {
	f.t.Helper()
	if tk.Created.IsZero() {
		tk.Created = time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	}
	if tk.Status == "" {
		tk.Status = ticket.StatusReady
	}
	if tk.Type == "" {
		tk.Type = ticket.TypeFeature
	}
	if tk.Priority == 0 {
		tk.Priority = 2
	}
	if tk.Deps == nil {
		tk.Deps = []string{}
	}
	if tk.Links == nil {
		tk.Links = []string{}
	}
	if err := f.store(ns).Create(tk); err != nil {
		f.t.Fatalf("seed %s/%s: %v", ns, tk.ID, err)
	}
}

// client writes a client machine's HOME: hosted mode against the fixture's
// server under token, and a checkout mapped for each project named. extra is
// merged into its config.
func (f *hostedFixture) client(token string, checkouts map[string]string, extra project.Config) string {
	f.t.Helper()
	home := f.t.TempDir()
	cfg := extra
	cfg.Server = f.url
	if cfg.Projects == nil {
		cfg.Projects = map[string]project.ProjectConfig{}
	}
	for ns, dir := range checkouts {
		p := cfg.Projects[ns]
		p.Path, p.Store = dir, "central"
		cfg.Projects[ns] = p
	}
	writeClientConfig(f.t, home, cfg)
	if err := os.WriteFile(filepath.Join(home, ".ticket", "server-token"), []byte(token+"\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return home
}

func writeClientConfig(t *testing.T, home string, cfg project.Config) {
	t.Helper()
	data, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(home, ".ticket"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ticket", "config.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// tk runs the CLI as the machine whose HOME is home, in dir, with env added.
func tk(t *testing.T, home, dir string, env []string, args ...string) tkRun {
	t.Helper()
	cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestHostedCLIHelper$", "--"}, args...)...)
	cmd.Dir = dir
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, project.StoreRootEnv+"=") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "TK_HOSTED_CLI_HELPER=1", "TK_HOSTED_HOME="+home)
	cmd.Env = append(cmd.Env, env...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	code := 0
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		code = exit.ExitCode()
	} else if err != nil {
		t.Fatalf("tk %s: %v", strings.Join(args, " "), err)
	}
	return tkRun{stdout: stdout.String(), stderr: stderr.String(), code: code}
}

// ok is tk that must exit 0.
func ok(t *testing.T, home, dir string, args ...string) string {
	t.Helper()
	r := tk(t, home, dir, nil, args...)
	if r.code != 0 {
		t.Fatalf("tk %s exited %d\nstdout: %s\nstderr: %s", strings.Join(args, " "), r.code, r.stdout, r.stderr)
	}
	return r.stdout
}

// same runs args on the client and, as the oracle, locally on the service
// host in its own checkout of the project, and requires identical stdout.
func (f *hostedFixture) same(home, dir, ns string, args ...string) string {
	f.t.Helper()
	return f.match(home, dir, args, ns, args...)
}

// match runs clientArgs on the client and oracleArgs locally on the service
// host in its checkout of ns, and requires identical stdout.
func (f *hostedFixture) match(home, dir string, clientArgs []string, ns string, oracleArgs ...string) string {
	f.t.Helper()
	got := ok(f.t, home, dir, clientArgs...)
	want := ok(f.t, f.serviceHome, f.serviceRepo[ns], oracleArgs...)
	if showText(clientArgs) {
		got, want = squeezeBlankLines(got), squeezeBlankLines(want)
	}
	if got != want {
		f.t.Errorf("tk %s: hosted output differs from tk %s on the local store\nhosted:\n%s\nlocal:\n%s", strings.Join(clientArgs, " "), strings.Join(oracleArgs, " "), got, want)
	}
	return got
}

// showText reports whether args run tk show, whose document hosted mode
// rebuilds from the ticket's sections: the text is the same, and the blank
// lines around an empty description are not kept.
func showText(args []string) bool {
	return slices.Contains(args, "show")
}

func squeezeBlankLines(s string) string {
	for strings.Contains(s, "\n\n\n") {
		s = strings.ReplaceAll(s, "\n\n\n", "\n\n")
	}
	return strings.TrimRight(s, "\n") + "\n"
}

// seedProjects files the tickets the resolution test reads: an epic and two
// children in alpha (one depending across into beta), beta's ticket and a
// Root idea.
func (f *hostedFixture) seedProjects() {
	f.seed("beta", &ticket.Ticket{ID: "beta-b001", Title: "Beta base", Status: ticket.StatusOpen, Body: "\nBeta's own work.\n\n## Acceptance Criteria\n\n- It builds.\n  verify: make\n"})
	f.seed("alpha", &ticket.Ticket{ID: "alpha-e001", Title: "Alpha epic", Type: ticket.TypeEpic, Status: ticket.StatusBacklog})
	f.seed("alpha", &ticket.Ticket{
		ID: "alpha-a001", Title: "Alpha leaf", Parent: "alpha-e001", Deps: []string{"beta/beta-b001"},
		Tags: []string{"cli", "hosted"}, ExternalRef: "GH-7", Priority: 1,
		Extra: map[string]string{"component": "client"},
		Body:  "\nWhat it is for.\n\n## Design\n\nHow it goes.\n\n## Acceptance Criteria\n\n- Marker written.\n  verify: touch marker\n- Looks right.\n  test: open it\n",
		Notes: []ticket.Note{{Timestamp: time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC), Text: "first note"}},
	})
	f.seed("alpha", &ticket.Ticket{ID: "alpha-a002", Title: "Alpha frontier", Parent: "alpha-e001"})
	f.seed(project.RootNamespace, &ticket.Ticket{ID: "idea-r001", Title: "Root idea", Status: ticket.StatusBacklog, Body: "\nAn idea with no repository.\n"})
}

func TestHostedCLIProjectResolution(t *testing.T) {
	f := newHostedFixture(t)
	f.seedProjects()
	aliceAlpha, aliceBeta := checkout(t, "alice alpha"), checkout(t, "alice beta")
	bobAlpha := checkout(t, "bob alpha")
	alice := f.client("alice-token", map[string]string{"alpha": aliceAlpha, "beta": aliceBeta}, project.Config{})
	bob := f.client("bob-token", map[string]string{"alpha": bobAlpha}, project.Config{})

	// No production store on either client: no central root, no tickets.
	for _, home := range []string{alice, bob} {
		cfg, err := os.ReadFile(filepath.Join(home, ".ticket", "config.yaml"))
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(cfg), "central_root") {
			t.Fatalf("client config carries a central root:\n%s", cfg)
		}
	}

	// Project-scoped: the checkout resolves alpha through the client's own
	// path mapping, and the rows are alpha's, IDs bare.
	rows := f.same(alice, aliceAlpha, "alpha", "query")
	if !strings.Contains(rows, `"id":"alpha-a001"`) || strings.Contains(rows, "beta-b001\",\"status") {
		t.Errorf("project-scoped query rows:\n%s", rows)
	}
	f.same(alice, aliceAlpha, "alpha", "query", ".priority == 1")
	f.same(alice, aliceAlpha, "alpha", "ls")
	f.same(alice, aliceAlpha, "alpha", "ls", "--all", "--parent", "alpha-e001")
	f.same(alice, aliceAlpha, "alpha", "frontier", "--json")
	f.same(alice, aliceAlpha, "alpha", "frontier", "--project", "alpha")
	f.same(alice, aliceAlpha, "alpha", "criteria", "alpha-a001", "--json")
	f.same(alice, aliceAlpha, "alpha", "show", "alpha-a001")
	f.same(alice, aliceAlpha, "alpha", "show", "alpha-e001")
	f.same(alice, aliceAlpha, "alpha", "show", "alpha-a001", "--metadata")
	// Qualified: a ticket in another namespace, named from alpha's checkout,
	// prints as the local store prints it from that namespace.
	f.match(alice, aliceAlpha, []string{"criteria", "beta/beta-b001", "--json"}, "beta", "--project", "beta", "criteria", "beta-b001", "--json")
	f.match(alice, aliceAlpha, []string{"show", "beta/beta-b001"}, "beta", "--project", "beta", "show", "beta-b001")
	f.same(alice, aliceAlpha, "alpha", "--project", "beta", "query")
	// Root.
	f.same(alice, aliceAlpha, "alpha", "--project", project.RootNamespace, "query")
	f.match(alice, aliceAlpha, []string{"show", "_root/idea-r001"}, "alpha", "--project", project.RootNamespace, "show", "idea-r001")
	// Every namespace, IDs qualified.
	all := f.same(alice, aliceAlpha, "alpha", "query", "--all-projects")
	for _, id := range []string{"alpha/alpha-a001", "beta/beta-b001", "_root/idea-r001"} {
		if !strings.Contains(all, `"id":"`+id+`"`) {
			t.Errorf("--all-projects lacks %s:\n%s", id, all)
		}
	}
	f.same(alice, aliceAlpha, "alpha", "ls", "--all-projects")

	// Status: the server's projects and counts, each client's own paths —
	// what Weft starts a run in.
	want := statusPaths(t, ok(t, f.serviceHome, f.serviceRepo["alpha"], "status", "--json"))
	for home, paths := range map[string]map[string]string{
		alice: {"alpha": aliceAlpha, "beta": aliceBeta},
		bob:   {"alpha": bobAlpha, "beta": ""},
	} {
		got := statusPaths(t, ok(t, home, aliceAlpha, "status", "--json"))
		for _, ns := range []string{"alpha", "beta"} {
			if got[ns].Path != paths[ns] || got[ns].Store != "central" || got[ns].Tickets != want[ns].Tickets {
				t.Errorf("status --json %s = %+v, want path %q, store central, %d tickets", ns, got[ns], paths[ns], want[ns].Tickets)
			}
		}
	}

	// A mutation by one client is what a second client reads.
	ok(t, alice, aliceAlpha, "add-note", "alpha-a001", "noted by alice")
	ok(t, alice, aliceAlpha, "edit", "alpha-a001", "--priority", "0", "--set", "component=server")
	ok(t, alice, aliceAlpha, "dep", "alpha-a002", "alpha-a001")
	// Tags split as a local edit splits them, empty parts dropped; a value
	// that leaves none is refused rather than read as no change.
	ok(t, alice, aliceAlpha, "edit", "alpha-a002", "--tags", " ui,, review ,")
	if r := tk(t, alice, aliceAlpha, nil, "edit", "alpha-a002", "--tags", ","); r.code == 0 || !strings.Contains(r.stderr, "hosted mode") {
		t.Errorf("edit --tags , exited %d: %s", r.code, r.stderr)
	}
	ok(t, alice, aliceAlpha, "attach", "alpha-a002", "--role", "after", "--attachment-id", "shot-1", "--link", "https://example.com/shot-1.png")
	created := ok(t, alice, aliceAlpha, "create", "Filed by alice", "-d", "Made through the server.")
	// The verdict ledger and the action receipt a land writes are part of
	// what show prints, metadata included.
	f.seed("alpha", &ticket.Ticket{ID: "alpha-l001", Title: "Landed by alice", Body: "\n## Acceptance Criteria\n\n- Looks right.\n  test: open it\n",
		Verdicts: []ticket.VerdictRow{{Ticket: "alpha/alpha-l001", SHA: "0123456789abcdef0123456789abcdef01234567", Class: ticket.VerdictTestVerified, Role: ticket.VerdictRoleVerifier, Evidence: "go test ./...", By: "verifier", At: "2026-12-03T10:00:00Z"}}})
	ok(t, alice, aliceAlpha, "land", "alpha-l001", "--commit", "89abcdef0123456789abcdef0123456789abcdef")
	for _, args := range [][]string{{"show", "alpha-l001"}, {"show", "alpha-l001", "--metadata"}} {
		shown := f.same(bob, bobAlpha, "alpha", args...)
		for _, want := range []string{"verdicts:", "0123456789abcdef0123456789abcdef01234567", "actions:", "89abcdef0123456789abcdef0123456789abcdef"} {
			if !strings.Contains(shown, want) {
				t.Errorf("tk %s lacks %q:\n%s", strings.Join(args, " "), want, shown)
			}
		}
	}
	f.same(bob, bobAlpha, "alpha", "query")
	f.same(bob, bobAlpha, "alpha", "show", "alpha-a001")
	rows = ok(t, bob, bobAlpha, "query")
	// The dep is stored as the server's ticket_dep stores one: qualified.
	for _, want := range []string{"noted by alice", `"priority":0`, `"component":"server"`, `"deps":["alpha/alpha-a001"]`, `"tags":["ui","review"]`, "shot-1", "Filed by alice"} {
		if !strings.Contains(rows, want) {
			t.Errorf("bob's query lacks %q after alice's writes:\n%s", want, rows)
		}
	}
	if !strings.Contains(created, "title: Filed by alice") && !strings.Contains(created, "# Filed by alice") {
		t.Errorf("create printed:\n%s", created)
	}
	// The server attributes the writes to the caller.
	if note := ok(t, f.serviceHome, f.serviceRepo["alpha"], "show", "alpha-a001"); !strings.Contains(note, "noted by alice") {
		t.Errorf("the service store lacks alice's note:\n%s", note)
	}

	// tk init on a client maps a checkout to a project the server registers,
	// and nothing else: an unregistered name is refused.
	bobBeta := checkout(t, "bob beta")
	ok(t, bob, bobBeta, "init", "--project", "beta")
	if got := statusPaths(t, ok(t, bob, bobBeta, "status", "--json")); got["beta"].Path != bobBeta {
		t.Errorf("after tk init, bob's beta path = %q, want %q", got["beta"].Path, bobBeta)
	}
	f.same(bob, bobBeta, "beta", "query")
	if r := tk(t, bob, bobBeta, nil, "init", "--project", "gamma"); r.code != 1 || !strings.Contains(r.stderr, "not registered") {
		t.Errorf("init of a project the server does not register exited %d: %s", r.code, r.stderr)
	}

	// Exit codes: a missing ticket fails on both; a store command is refused.
	if r := tk(t, alice, aliceAlpha, nil, "show", "nope-0000"); r.code != 1 {
		t.Errorf("show of a missing ticket exited %d: %s", r.code, r.stderr)
	}
	if r := tk(t, alice, aliceAlpha, nil, "sync"); r.code != 1 || !strings.Contains(r.stderr, "hosted mode") {
		t.Errorf("sync in hosted mode exited %d: %s", r.code, r.stderr)
	}
}

// claimVariance is what two runs of the same claim commands differ in: the
// clock, and the machine a claim names, which is the server's for one made
// through it.
var claimVariance = regexp.MustCompile(`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\dZ|on \S+ until|on \S+, which|"machine": "[^"]+"`)

func TestHostedCLIClaims(t *testing.T) {
	f := newHostedFixture(t)
	// The same ticket in two projects: the client claims alpha's through the
	// server, and the oracle beta's on the local store.
	for _, ns := range []string{"alpha", "beta"} {
		f.seed(ns, &ticket.Ticket{ID: "leaf-c001", Title: "Claimed"})
	}
	dir := checkout(t, "alice alpha")
	alice := f.client("alice-token", map[string]string{"alpha": dir}, project.Config{})
	held := func() *ticket.Claim {
		t.Helper()
		tk, err := f.store("alpha").Get("leaf-c001")
		if err != nil {
			t.Fatal(err)
		}
		return ticket.ClaimOf(tk)
	}

	for _, step := range []struct {
		args   []string
		holder string
		ttl    time.Duration
		prints string
	}{
		{[]string{"claim", "leaf-c001", "--owner", "run-1", "--ttl", "30m"}, "run-1", 30 * time.Minute, "Claimed leaf-c001 for run-1"},
		{[]string{"claim", "leaf-c001", "--owner", "run-1", "--ttl", "90m", "--json"}, "run-1", 90 * time.Minute, `"claim"`},
		{[]string{"claim", "leaf-c001", "--owner", "run-2", "--takeover", "--json"}, "run-2", ticket.DefaultClaimTTL, `"replaced"`},
		{[]string{"claim", "leaf-c001", "--owner", "run-1", "--takeover"}, "run-1", ticket.DefaultClaimTTL, "Replaced the claim of run-2"},
		{[]string{"release", "leaf-c001", "--owner", "run-1", "--json"}, "", 0, `"released"`},
		{[]string{"release", "leaf-c001", "--owner", "run-1", "--json"}, "", 0, `"id"`},
		{[]string{"release", "leaf-c001", "--owner", "run-1"}, "", 0, "holds no claim"},
		{[]string{"claim", "leaf-c001", "--owner", "run-3"}, "run-3", ticket.DefaultClaimTTL, "Claimed"},
		{[]string{"release", "leaf-c001", "--owner", "run-3"}, "", 0, "Released run-3's claim"},
	} {
		name := "tk " + strings.Join(step.args, " ")
		start := time.Now().Truncate(time.Second)
		got := ok(t, alice, dir, step.args...)
		end := time.Now()
		want := ok(t, f.serviceHome, f.serviceRepo["beta"], step.args...)
		if claimVariance.ReplaceAllString(got, "*") != claimVariance.ReplaceAllString(want, "*") {
			t.Errorf("%s: hosted output differs from the local store\nhosted:\n%s\nlocal:\n%s", name, got, want)
		}
		if !strings.Contains(got, step.prints) {
			t.Errorf("%s lacks %q:\n%s", name, step.prints, got)
		}
		c := held()
		if step.holder == "" {
			if c != nil {
				t.Errorf("%s left the claim %+v", name, c)
			}
			continue
		}
		if c == nil || c.Owner != step.holder || c.Expires.Before(start.Add(step.ttl)) || c.Expires.After(end.Add(step.ttl)) {
			t.Errorf("%s: the server's ticket holds %+v, want %s's for %s", name, c, step.holder, step.ttl)
		}
	}

	// Refused, and the server's ticket is left as it was: another owner's live
	// claim, and a ttl too short to be one, which is not read as the default.
	ok(t, alice, dir, "claim", "leaf-c001", "--owner", "run-1")
	before := treeDigest(t, filepath.Join(f.root, "tickets"))
	for _, refused := range []struct {
		args   []string
		stderr string
	}{
		{[]string{"claim", "leaf-c001", "--owner", "run-2"}, "Error: claim conflict: "},
		{[]string{"claim", "leaf-c001", "--owner", "run-2", "--json"}, "Error: claim conflict: "},
		{[]string{"release", "leaf-c001", "--owner", "run-2"}, "Error: claim conflict: "},
		{[]string{"claim", "leaf-c001", "--owner", "run-1", "--ttl", "0"}, "ttl 0s must be at least 1s"},
	} {
		r := tk(t, alice, dir, nil, refused.args...)
		if r.code == 0 || r.stdout != "" || !strings.Contains(r.stderr, refused.stderr) {
			t.Errorf("tk %s exited %d, want a refusal with %q: %s%s", strings.Join(refused.args, " "), r.code, refused.stderr, r.stdout, r.stderr)
		}
	}
	if got := treeDigest(t, filepath.Join(f.root, "tickets")); got != before {
		t.Errorf("a refused claim or release changed the store:\nbefore:\n%s\nafter:\n%s", before, got)
	}
}

// syncing puts the store under git with a bare remote, and restarts the tk
// server reporting the maintenance returned, whose cycles the test ticks.
func (f *hostedFixture) syncing() (m *maintenance, bare string) {
	f.t.Helper()
	bare = f.t.TempDir()
	runGit(f.t, bare, "init", "-q", "--bare")
	runGit(f.t, f.root, "init", "-q")
	runGit(f.t, f.root, "config", "user.email", "test@test.com")
	runGit(f.t, f.root, "config", "user.name", "test")
	runGit(f.t, f.root, "add", "-A")
	runGit(f.t, f.root, "commit", "-q", "-m", "seed")
	runGit(f.t, f.root, "remote", "add", "origin", bare)
	runGit(f.t, f.root, "push", "-q", "-u", "origin", "HEAD")
	m, err := newMaintenance()
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(m.release)
	f.maintenance = func() (func() server.MaintenanceStatus, error) { return m.Status, nil }
	f.restart()
	return m, bare
}

// hostedSyncStatus is the sync status a client of the fixture's server prints:
// sync_status under --json, which the line below server: in the text repeats.
func (f *hostedFixture) hostedSyncStatus() string {
	f.t.Helper()
	home, dir := f.client("alice-token", nil, project.Config{}), f.t.TempDir()
	out := ok(f.t, home, dir, "--json", "status")
	var s statusInfo
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		f.t.Fatalf("--json status: %v\n%s", err, out)
	}
	lines := fmt.Sprintf("\nserver:        %s\nsync status:   %s\n", f.url, s.SyncStatus)
	if text := ok(f.t, home, dir, "status"); !strings.Contains(text, lines) {
		f.t.Errorf("tk status lacks %q:\n%s", lines, text)
	}
	return s.SyncStatus
}

func TestHostedStatusSyncOK(t *testing.T) {
	f := newHostedFixture(t)
	m, _ := f.syncing()
	m.tick(context.Background())
	if st := m.Status().Sync; st.LastError != "" || st.LastSuccess == nil {
		t.Fatalf("the server's sync = %+v, want a clean cycle", st)
	}
	if got := f.hostedSyncStatus(); got != "ok" {
		t.Errorf("sync_status after a clean cycle = %q, want ok", got)
	}
}

func TestHostedStatusSyncBlocked(t *testing.T) {
	f := newHostedFixture(t)
	m, bare := f.syncing()
	// A clean cycle first: the last success the server keeps through the
	// failure must not read as a clean sync.
	m.tick(context.Background())
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte("#!/bin/sh\necho remote is refusing pushes >&2\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	f.seed("alpha", &ticket.Ticket{ID: "alpha-s001", Title: "Not pushed"})
	m.tick(context.Background())
	st := m.Status().Sync
	if st.LastSuccess == nil || !strings.Contains(st.LastError, "remote is refusing pushes") {
		t.Fatalf("the server's sync = %+v, want a rejected push after a clean cycle", st)
	}
	if got := f.hostedSyncStatus(); got != "blocked: "+st.LastError {
		t.Errorf("sync_status after a rejected push = %q, want %q", got, "blocked: "+st.LastError)
	}
}

// A server that runs no sync loop, and one whose loop has run no cycle yet,
// report no error, which is not a clean sync.
func TestHostedStatusSyncUnreported(t *testing.T) {
	f := newHostedFixture(t)
	const want = "unknown: the server reports no sync state"
	if got := f.hostedSyncStatus(); got != want {
		t.Errorf("sync_status from a server with no maintenance = %q, want %q", got, want)
	}
	f.syncing()
	if got := f.hostedSyncStatus(); got != want {
		t.Errorf("sync_status before the first cycle = %q, want %q", got, want)
	}
}

// statusPaths is `tk status --json`'s project rows by name, as Weft reads them.
func statusPaths(t *testing.T, out string) map[string]projectStatus {
	t.Helper()
	var s statusInfo
	if err := json.Unmarshal([]byte(out), &s); err != nil {
		t.Fatalf("status --json: %v\n%s", err, out)
	}
	rows := map[string]projectStatus{}
	for _, p := range s.Projects {
		rows[p.Name] = p
	}
	return rows
}

// verifyReport decodes tk verify --json.
func verifyReport(t *testing.T, out string) ticket.VerifyReport {
	t.Helper()
	var r ticket.VerifyReport
	if err := json.Unmarshal([]byte(out), &r); err != nil {
		t.Fatalf("verify --json: %v\n%s", err, out)
	}
	return r
}

// testResults is the ticket's Test Results as the service store holds them.
func (f *hostedFixture) testResults(ns, id string) string {
	f.t.Helper()
	tk, err := f.store(ns).Get(id)
	if err != nil {
		f.t.Fatal(err)
	}
	_, _, _, results := ticket.BodySections(tk.Body)
	return results
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func TestHostedCLILocalVerification(t *testing.T) {
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "alpha-v001", Title: "Verified on the client", Body: "\nRuns where the code is.\n\n## Acceptance Criteria\n\n" +
		"- The marker is written.\n  verify: touch hosted-ran\n" +
		"- Refused by this machine's policy.\n  verify: cat checkout.txt\n" +
		"- Bounded by this machine's timeout.\n  verify: sleep 5\n" +
		"- A person looks.\n  test: open it\n"})

	// The client allows touch and sleep and bounds alpha at one second; the
	// service host allows cat and bounds nothing. The client's policy is the
	// one in force.
	main := checkout(t, "alice alpha")
	worktree := filepath.Join(t.TempDir(), "candidate")
	runGit(t, main, "worktree", "add", "-q", "-b", "candidate", worktree)
	if resolved, err := filepath.EvalSymlinks(worktree); err == nil {
		worktree = resolved
	}
	alice := f.client("alice-token", map[string]string{"alpha": main}, project.Config{
		VerifyAllow: []string{"touch", "sleep"},
		Projects:    map[string]project.ProjectConfig{"alpha": {VerifyTimeout: "1s"}},
	})

	// Check-only: nothing runs and nothing is recorded; the caller's policy
	// decides.
	if r := tk(t, alice, main, nil, "verify", "alpha-v001", "--criterion", "1", "--check", "--json"); r.code != 0 || verifyReport(t, r.stdout).Results[0].Status != string(ticket.VerifyRunnable) {
		t.Errorf("--check of an allowed criterion exited %d: %s%s", r.code, r.stdout, r.stderr)
	}
	if r := tk(t, alice, main, nil, "verify", "alpha-v001", "--criterion", "2", "--check", "--json"); r.code != verifyRefusedExit || verifyReport(t, r.stdout).Results[0].Status != string(ticket.VerifyRefused) {
		t.Errorf("--check of a criterion this machine's verify_allow refuses exited %d: %s%s", r.code, r.stdout, r.stderr)
	}
	if exists(filepath.Join(main, "hosted-ran")) || exists(filepath.Join(worktree, "hosted-ran")) {
		t.Fatal("--check ran the command")
	}
	if got := f.testResults("alpha", "alpha-v001"); got != "" {
		t.Fatalf("--check recorded a result:\n%s", got)
	}

	r := tk(t, alice, main, nil, "verify", "alpha-v001", "--dir", worktree, "--candidate", "cand-7f3a", "--json")
	if r.code != 1 {
		t.Fatalf("verify with a refused and a timed-out criterion exited %d, want 1: %s%s", r.code, r.stdout, r.stderr)
	}
	report := verifyReport(t, r.stdout)
	want := []ticket.VerifyStatus{ticket.VerifyPass, ticket.VerifyRefused, ticket.VerifyFail, ticket.VerifyWaiting}
	for i, res := range report.Results {
		if res.Status != string(want[i]) {
			t.Errorf("criterion %d is %s, want %s: %+v", i+1, res.Status, want[i], res)
		}
	}
	if !strings.Contains(report.Results[2].Output, "timed out") && !strings.Contains(report.Results[2].Output, "1s") {
		t.Errorf("the timed-out criterion's output does not name the bound: %q", report.Results[2].Output)
	}
	if report.ID != "alpha-v001" || report.Dir != worktree || report.Candidate != "cand-7f3a" || report.AcceptanceID == "" || report.RecordError != "" {
		t.Errorf("report = id %q dir %q candidate %q acceptance %q record_error %q", report.ID, report.Dir, report.Candidate, report.AcceptanceID, report.RecordError)
	}

	// Only the linked worktree saw the command: not the main checkout, and
	// not the service host's checkout of the project.
	if !exists(filepath.Join(worktree, "hosted-ran")) {
		t.Error("the command did not run in the linked worktree")
	}
	if exists(filepath.Join(main, "hosted-ran")) || exists(filepath.Join(f.serviceRepo["alpha"], "hosted-ran")) {
		t.Error("the command's effect reached a checkout other than the worktree")
	}

	// The recorded result is on the ticket, naming the acceptance ID, the
	// candidate and the directory the commands ran in.
	recorded := f.testResults("alpha", "alpha-v001")
	for _, want := range []string{"checkout " + worktree, "acceptance " + report.AcceptanceID, "candidate cand-7f3a", "- PASS (exit 0): The marker is written.", "- REFUSED (cat checkout.txt)", "- WAITING: A person looks."} {
		if !strings.Contains(recorded, want) {
			t.Errorf("recorded Test Results lack %q:\n%s", want, recorded)
		}
	}
	criteria := ok(t, alice, main, "criteria", "alpha-v001", "--json")
	if !strings.Contains(criteria, `"acceptance_id": "`+report.AcceptanceID+`"`) {
		t.Errorf("the recorded acceptance ID is not the ticket's:\n%s", criteria)
	}

	// One criterion, recorded: its result alone lands on the ticket, under
	// the whole contract's acceptance ID, with this run's provenance.
	if err := os.Remove(filepath.Join(worktree, "hosted-ran")); err != nil {
		t.Fatal(err)
	}
	r = tk(t, alice, main, nil, "verify", "alpha-v001", "--criterion", "1", "--dir", worktree, "--candidate", "cand-one", "--json")
	if r.code != 0 {
		t.Fatalf("verify --criterion 1 exited %d: %s%s", r.code, r.stdout, r.stderr)
	}
	one := verifyReport(t, r.stdout)
	if one.RecordError != "" || len(one.Results) != 1 || one.AcceptanceID != report.AcceptanceID || one.Candidate != "cand-one" || one.Dir != worktree {
		t.Errorf("single-criterion report = %+v", one)
	}
	if !exists(filepath.Join(worktree, "hosted-ran")) {
		t.Error("the single criterion did not run in the worktree")
	}
	recorded = f.testResults("alpha", "alpha-v001")
	for _, want := range []string{"checkout " + worktree, "acceptance " + report.AcceptanceID, "candidate cand-one", "- PASS (exit 0): The marker is written."} {
		if !strings.Contains(recorded, want) {
			t.Errorf("Test Results after verify --criterion 1 lack %q:\n%s", want, recorded)
		}
	}
	if strings.Contains(recorded, "A person looks.") || strings.Contains(recorded, "cand-7f3a") {
		t.Errorf("verify --criterion 1 recorded more than its criterion:\n%s", recorded)
	}

	// --policy reports this machine's policy for the project.
	if policy := ok(t, alice, main, "verify", "--policy"); !strings.Contains(policy, "verify_allow: touch, sleep") || !strings.Contains(policy, "verify_timeout (alpha): 1s") {
		t.Errorf("verify --policy:\n%s", policy)
	}
}

func TestHostedCLIVerifyWriteback(t *testing.T) {
	f := newHostedFixture(t)
	projectDir := filepath.Join(f.root, "tickets", "alpha")
	// The criterion's own command rewrites the contract on the server while
	// the run is under way: it appends a criterion to the ticket.
	changing := filepath.Join(projectDir, "alpha-w001.md")
	f.seed("alpha", &ticket.Ticket{ID: "alpha-w001", Title: "Contract changes mid-run", Body: "\n## Acceptance Criteria\n\n" +
		"- The contract changes under the run.\n  verify: sh -c 'printf \"%s\\\\n\" \"- Added while it ran.\" >> " + changing + "'\n"})
	// The criterion's command makes the server's project directory
	// unwritable, so the record cannot be saved.
	f.seed("alpha", &ticket.Ticket{ID: "alpha-w002", Title: "Record cannot be saved", Body: "\n## Acceptance Criteria\n\n" +
		"- The store refuses the record.\n  verify: chmod 0555 " + projectDir + "\n"})
	t.Cleanup(func() { os.Chmod(projectDir, 0o755) })

	main := checkout(t, "alice alpha")
	alice := f.client("alice-token", map[string]string{"alpha": main}, project.Config{VerifyAllow: []string{"sh", "chmod"}})

	// The command passed; the record was refused against criteria that are
	// no longer the ticket's, and nothing old is attached to the new ones.
	before := ok(t, alice, main, "criteria", "alpha-w001", "--json")
	r := tk(t, alice, main, nil, "verify", "alpha-w001", "--json")
	if r.code != 0 {
		t.Fatalf("a passing run whose record was refused exited %d, want the run's own 0: %s%s", r.code, r.stdout, r.stderr)
	}
	report := verifyReport(t, r.stdout)
	if len(report.Results) != 1 || report.Results[0].Status != string(ticket.VerifyPass) || !report.OK {
		t.Errorf("the command's result is not reported as it ran: %+v", report)
	}
	if !strings.Contains(report.RecordError, "criteria") || !strings.Contains(report.RecordError, report.AcceptanceID) {
		t.Errorf("record_error does not say the criteria changed: %q", report.RecordError)
	}
	after := ok(t, alice, main, "criteria", "alpha-w001", "--json")
	if before == after || !strings.Contains(after, "Added while it ran.") {
		t.Fatalf("the contract did not change during the run:\nbefore %s\nafter %s", before, after)
	}
	if got := f.testResults("alpha", "alpha-w001"); got != "" {
		t.Errorf("a result was attached to the changed criteria:\n%s", got)
	}

	// The record cannot be saved: the run's result stands, the failure to
	// record it is a warning beside it, and the exit code is the run's.
	r = tk(t, alice, main, nil, "verify", "alpha-w002")
	os.Chmod(projectDir, 0o755)
	if r.code != 0 {
		t.Fatalf("a passing run whose record failed exited %d, want the run's own 0: %s%s", r.code, r.stdout, r.stderr)
	}
	if !strings.Contains(r.stdout, "PASS (exit 0) The store refuses the record.") || !strings.Contains(r.stdout, "1 pass, 0 fail") {
		t.Errorf("the command's result is not printed:\n%s", r.stdout)
	}
	if !strings.Contains(r.stderr, "warning: failed to record verify results:") {
		t.Errorf("the recording failure is not reported apart from the result:\n%s", r.stderr)
	}
	if got := f.testResults("alpha", "alpha-w002"); got != "" {
		t.Errorf("a record was written although saving failed:\n%s", got)
	}
}

// treeDigest is every file under dir with its contents, to show nothing in
// it changed.
func treeDigest(t *testing.T, dir string) string {
	t.Helper()
	var b strings.Builder
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		fmt.Fprintf(&b, "%s %x\n", path, sha256.Sum256(data))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return b.String()
}

func TestHostedCLIUnavailable(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	os.Unsetenv(project.StoreRootEnv)

	// An old clone of production on the client, still named by central_root,
	// holding a ticket the server would answer for.
	clone := t.TempDir()
	cloneStore := ticket.NewProjectFileStore(filepath.Join(clone, "tickets", "alpha"), "alpha")
	if err := os.MkdirAll(cloneStore.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := cloneStore.Create(&ticket.Ticket{ID: "alpha-s001", Title: "Stale title", Status: ticket.StatusReady, Type: ticket.TypeFeature, Priority: 2, Deps: []string{}, Links: []string{}, Created: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(clone, "config.yaml"), []byte("projects:\n  alpha:\n    store: central\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A server that is down: the port was bound once and is closed now.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	down := "http://" + ln.Addr().String()
	ln.Close()
	// And one behind a proxy that answers for it with a 502 page.
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "<html>502 Bad Gateway</html>", http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)

	main := checkout(t, "client alpha")
	for _, server := range []string{down, proxy.URL} {
		home := t.TempDir()
		writeClientConfig(t, home, project.Config{
			Server:      server,
			CentralRoot: clone,
			Projects:    map[string]project.ProjectConfig{"alpha": {Path: main, Store: "central"}},
		})
		if err := os.WriteFile(filepath.Join(home, ".ticket", "server-token"), []byte("alice-token"), 0o600); err != nil {
			t.Fatal(err)
		}
		cloneBefore, homeBefore := treeDigest(t, clone), treeDigest(t, home)

		for _, args := range [][]string{
			{"show", "alpha-s001"},
			{"query"},
			{"query", "--all-projects"},
			{"ls"},
			{"status", "--json"},
			{"criteria", "alpha-s001"},
			{"add-note", "alpha-s001", "queued?"},
			{"edit", "alpha-s001", "--priority", "1"},
			{"create", "Written while down"},
			{"land", "alpha-s001", "--commit", "0123456789abcdef0123456789abcdef01234567"},
			{"verify", "alpha-s001"},
			{"claim", "alpha-s001", "--owner", "run-1"},
			{"release", "alpha-s001", "--owner", "run-1"},
		} {
			r := tk(t, home, main, nil, args...)
			if r.code == 0 {
				t.Errorf("tk %s with the server at %s unavailable exited 0:\n%s", strings.Join(args, " "), server, r.stdout)
			}
			if !strings.Contains(r.stderr, "tk server "+server) || !(strings.Contains(r.stderr, "unreachable") || strings.Contains(r.stderr, "unavailable")) {
				t.Errorf("tk %s: the failure does not name the unavailable server:\n%s", strings.Join(args, " "), r.stderr)
			}
			if strings.Contains(r.stdout, "Stale title") {
				t.Errorf("tk %s read the old clone:\n%s", strings.Join(args, " "), r.stdout)
			}
		}
		// Nothing was written to the clone, and no edit was queued anywhere
		// on the client.
		if got := treeDigest(t, clone); got != cloneBefore {
			t.Errorf("the old clone changed:\nbefore:\n%s\nafter:\n%s", cloneBefore, got)
		}
		if got := treeDigest(t, home); got != homeBefore {
			t.Errorf("the client's HOME changed:\nbefore:\n%s\nafter:\n%s", homeBefore, got)
		}
	}

	// An explicit isolated store keeps working, and never contacts
	// production even when the machine's config names a server.
	var contacted atomic.Int32
	recorder := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		contacted.Add(1)
		http.Error(w, `{"error":"production","kind":"unavailable"}`, http.StatusServiceUnavailable)
	}))
	t.Cleanup(recorder.Close)
	home := t.TempDir()
	writeClientConfig(t, home, project.Config{Server: recorder.URL})
	if err := os.WriteFile(filepath.Join(home, ".ticket", "server-token"), []byte("alice-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	isolated := []string{project.StoreRootEnv + "=" + t.TempDir()}
	sandbox := checkout(t, "sandbox")
	for _, args := range [][]string{
		{"init", "--yes", "--project", "sandbox"},
		{"create", "Isolated ticket", "-d", "Stays in the sandbox."},
		{"query"},
		{"ls"},
		{"status", "--json"},
	} {
		r := tk(t, home, sandbox, isolated, args...)
		if r.code != 0 {
			t.Fatalf("tk %s under %s exited %d:\n%s%s", strings.Join(args, " "), project.StoreRootEnv, r.code, r.stdout, r.stderr)
		}
		if args[0] == "query" && !strings.Contains(r.stdout, "Isolated ticket") {
			t.Errorf("the isolated store does not hold the ticket created in it:\n%s", r.stdout)
		}
	}
	if n := contacted.Load(); n != 0 {
		t.Errorf("the isolated store contacted the configured server %d times", n)
	}
}

// TestHostedCLIListingsReadOnce holds each hosted listing to one read of the
// server: every row it prints comes off one snapshot, as a local listing's
// do, so a ticket another client deletes once that read is answered cannot
// fail the listing.
func TestHostedCLIListingsReadOnce(t *testing.T) {
	f := newHostedFixture(t)
	f.seedProjects()
	// A child of alpha's epic in beta, so a project-scoped --parent listing
	// hides one and says so.
	f.seed("beta", &ticket.Ticket{ID: "beta-c001", Title: "Beta child", Parent: "alpha/alpha-e001"})

	// The client reaches the server through a proxy that records every read
	// but /api/status, which only resolves the project, and runs afterRead,
	// once, when the first such read has been answered and before the client
	// receives it.
	var (
		mu        sync.Mutex
		reads     []string
		afterRead func()
	)
	target, err := url.Parse(f.url)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	proxy.ModifyResponse = func(resp *http.Response) error {
		if resp.Request.URL.Path == "/api/status" {
			return nil
		}
		mu.Lock()
		reads = append(reads, resp.Request.Method+" "+resp.Request.URL.RequestURI())
		hook := afterRead
		afterRead = nil
		mu.Unlock()
		if hook != nil {
			hook()
		}
		return nil
	}
	front := httptest.NewServer(proxy)
	t.Cleanup(front.Close)
	direct := f.url
	f.url = front.URL
	dir := checkout(t, "alice alpha")
	alice := f.client("alice-token", map[string]string{"alpha": dir}, project.Config{})
	f.url = direct
	readsOf := func(args []string) []string {
		t.Helper()
		mu.Lock()
		defer mu.Unlock()
		got := reads
		reads = nil
		if len(got) != 1 {
			t.Errorf("tk %s made %d reads of the server, want 1: %v", strings.Join(args, " "), len(got), got)
		}
		return got
	}

	for _, args := range [][]string{
		{"query"},
		{"query", "--all-projects"},
		{"ls"},
		{"ls", "--all-projects"},
		{"frontier", "--json"},
		{"frontier", "--json", "--parent", "alpha/alpha-e001"},
		{"frontier"},
	} {
		f.same(alice, dir, "alpha", args...)
		readsOf(args)
	}
	// --parent: the parent is resolved, and the membership and the line
	// saying a child is hidden come, off the same read as the rows. A
	// fragment resolves and an ambiguous one is refused, as locally.
	sameRun := func(args []string, code int) {
		t.Helper()
		got := tk(t, alice, dir, nil, args...)
		want := tk(t, f.serviceHome, f.serviceRepo["alpha"], nil, args...)
		if got.code != code || got.code != want.code || got.stdout != want.stdout || got.stderr != want.stderr {
			t.Errorf("tk %s: hosted run differs from the local store, or does not exit %d\nhosted (exit %d):\n%s%s\nlocal (exit %d):\n%s%s", strings.Join(args, " "), code, got.code, got.stdout, got.stderr, want.code, want.stdout, want.stderr)
		}
		readsOf(args)
	}
	for _, args := range [][]string{
		{"ls", "--all", "--parent", "alpha-e001"},
		{"ls", "--all", "--parent", "e001"},
		{"ls", "--all-projects", "--all", "--parent", "alpha/alpha-e001"},
	} {
		sameRun(args, 0)
	}
	sameRun([]string{"ls", "--all", "--parent", "a00"}, 1)
	if got := tk(t, alice, dir, nil, "ls", "--parent", "alpha-a001"); got.code != 1 || !strings.Contains(got.stderr, "--parent alpha/alpha-a001 is type feature, not an epic") {
		t.Errorf("ls --parent of a leaf exited %d: %s", got.code, got.stderr)
	}
	if got := tk(t, alice, dir, nil, "ls", "--parent", "alpha-nope"); got.code != 1 || !strings.Contains(got.stderr, "ticket alpha/alpha-nope not found") {
		t.Errorf("ls --parent of a missing epic exited %d: %s", got.code, got.stderr)
	}
	mu.Lock()
	reads = nil
	mu.Unlock()

	// Another client deletes a ticket the listing covers once the listing's
	// read is answered: the listing prints the ticket as that read held it.
	for _, args := range [][]string{{"query"}, {"frontier", "--json"}} {
		mu.Lock()
		afterRead = func() {
			if err := f.store("alpha").Delete("alpha-a002"); err != nil {
				t.Errorf("delete alpha-a002: %v", err)
			}
		}
		mu.Unlock()
		got := tk(t, alice, dir, nil, args...)
		if got.code != 0 || !strings.Contains(got.stdout, "alpha-a002") {
			t.Errorf("tk %s with a ticket deleted under it exited %d:\n%s%s", strings.Join(args, " "), got.code, got.stdout, got.stderr)
		}
		readsOf(args)
		f.seed("alpha", &ticket.Ticket{ID: "alpha-a002", Title: "Alpha frontier", Parent: "alpha-e001"})
	}

	// An epic ID two files claim is nobody's: --parent naming it is refused
	// as the duplicate it is, not listed as an epic with no children.
	epic, err := os.ReadFile(filepath.Join(f.root, "tickets", "alpha", "alpha-e001.md"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(f.root, "tickets", "alpha", "alpha-e001-copy.md"), epic, 0o644); err != nil {
		t.Fatal(err)
	}
	// The local run also warns of the two files, which a hosted client does
	// not read, so the refusal is compared on its own.
	refusal := func(stderr string) string {
		lines := strings.Split(strings.TrimSpace(stderr), "\n")
		return lines[len(lines)-1]
	}
	for _, args := range [][]string{{"ls", "--all", "--parent", "alpha-e001"}, {"ls", "--all", "--parent", "e001"}} {
		got := tk(t, alice, dir, nil, args...)
		want := tk(t, f.serviceHome, f.serviceRepo["alpha"], nil, args...)
		if got.code != 1 || want.code != 1 || got.stdout != want.stdout || refusal(got.stderr) != refusal(want.stderr) || !strings.Contains(got.stderr, "ticket alpha/alpha-e001 is claimed by more than one file") {
			t.Errorf("tk %s with a duplicated epic: hosted refusal differs from the local store\nhosted (exit %d):\n%s%s\nlocal (exit %d):\n%s%s", strings.Join(args, " "), got.code, got.stdout, got.stderr, want.code, want.stdout, want.stderr)
		}
		readsOf(args)
	}
}

// A machine that had a central root keeps only each project's path in its
// local config — `store: central` was in the shared config, which a hosted
// machine no longer reads. Adding `server:` to it must leave its checkouts
// registered: verify runs in them, and --repo <name> resolves to them.
func TestHostedCLIPathOnlyConfig(t *testing.T) {
	f := newHostedFixture(t)
	f.seed("alpha", &ticket.Ticket{ID: "alpha-p001", Title: "Verified from a migrated machine", Body: "\n## Acceptance Criteria\n\n- The marker is written.\n  verify: touch pathonly-ran\n"})
	f.seed("beta", &ticket.Ticket{ID: "beta-p001", Title: "Beta on a migrated machine"})

	alpha, beta := checkout(t, "migrated alpha"), checkout(t, "migrated beta")
	home := t.TempDir()
	// gone is a leftover the server does not register.
	gone := checkout(t, "migrated gone")
	config := fmt.Sprintf("central_root: %s\nserver: %s\nverify_allow:\n    - touch\nprojects:\n    alpha:\n        path: %s\n    beta:\n        path: %s\n    gone:\n        path: %s\n", t.TempDir(), f.url, alpha, beta, gone)
	if err := os.MkdirAll(filepath.Join(home, ".ticket"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ticket", "config.yaml"), []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".ticket", "server-token"), []byte("alice-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	elsewhere := t.TempDir()

	r := tk(t, home, alpha, nil, "verify", "alpha-p001", "--json")
	if r.code != 0 || verifyReport(t, r.stdout).RecordError != "" {
		t.Fatalf("verify in a path-only checkout exited %d: %s%s", r.code, r.stdout, r.stderr)
	}
	if !exists(filepath.Join(alpha, "pathonly-ran")) {
		t.Error("the command did not run in the configured checkout")
	}
	if got := f.testResults("alpha", "alpha-p001"); !strings.Contains(got, "checkout "+alpha) {
		t.Errorf("the record does not name the checkout:\n%s", got)
	}

	r = tk(t, home, elsewhere, nil, "verify", "alpha-p001", "--repo", "alpha", "--criterion", "1", "--check")
	if r.code != 0 {
		t.Errorf("verify --repo alpha from outside the checkout exited %d: %s%s", r.code, r.stdout, r.stderr)
	}
	f.same(home, elsewhere, "beta", "query", "--repo", "beta")
	f.same(home, elsewhere, "beta", "show", "beta-p001", "--repo", "beta")

	// Status reports the server's registrations: the mapped projects it
	// holds are central, and the leftover it does not is listed with its
	// path but no store, as a local machine lists an unregistered entry.
	rows := statusPaths(t, ok(t, home, elsewhere, "status", "--json"))
	for name, dir := range map[string]string{"alpha": alpha, "beta": beta} {
		if rows[name].Store != "central" || rows[name].Path != dir {
			t.Errorf("status row for %s = %+v, want store central at %s", name, rows[name], dir)
		}
	}
	if rows["gone"].Store != "" || rows["gone"].Path != gone || rows["gone"].Tickets != 0 {
		t.Errorf("status row for a project the server does not register = %+v, want no store at %s", rows["gone"], gone)
	}
	if text := ok(t, home, elsewhere, "status"); strings.Contains(text, "gone") && strings.Contains(text, "central") {
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, "gone") && strings.Contains(line, "central") {
				t.Errorf("status prints the unregistered project as central: %q", line)
			}
		}
	}
}
