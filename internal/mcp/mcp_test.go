package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	ticketmcp "github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestMain points the user cache directory at a temp tree, so the per-ticket
// lock files a write takes (see ticket.FileStore.lockFile) land there and go
// away with it rather than accumulating in the developer's real cache
// directory. Both variables: os.UserCacheDir reads HOME on darwin and prefers
// XDG_CACHE_HOME elsewhere.
//
// It also replaces the global and system git config, as cmd's TestMain does,
// so neither the fixtures' git nor the git the code under test runs sees a
// developer's `commit.gpgsign` or similar setting, which fails a fixture
// commit. GIT_CONFIG_GLOBAL is a file rather than os.DevNull so it can turn off
// auto-maintenance: each fixture commit otherwise spawns a detached
// `git maintenance run --auto` that can still be writing into the repo while
// t.TempDir removes it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "tk-test-cache")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOME", dir)
	os.Setenv("XDG_CACHE_HOME", filepath.Join(dir, "cache"))
	gitConfig := filepath.Join(dir, "gitconfig")
	if err := os.WriteFile(gitConfig, []byte("[maintenance]\n\tauto = false\n"), 0o644); err != nil {
		panic(err)
	}
	os.Setenv("GIT_CONFIG_GLOBAL", gitConfig)
	os.Setenv("GIT_CONFIG_SYSTEM", os.DevNull)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func testServer(t *testing.T) *mcp.ClientSession {
	t.Helper()
	session, _ := testServerDir(t)
	return session
}

// testServerDir is testServer with the store directory handed back, for a test
// that has to reach the stored files directly — to plant one the tools
// themselves cannot write, or to read back what they wrote.
func testServerDir(t *testing.T) (*mcp.ClientSession, string) {
	t.Helper()
	dir := t.TempDir()
	store := ticket.NewFileStore(dir)
	server := ticketmcp.NewServer(store, "", "")

	st, ct := mcp.NewInMemoryTransports()

	ctx := context.Background()
	runServer(t, server.Run, st)

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session, dir
}

// runServer starts run — a server's Run method — over st on a context the test
// owns, and joins the goroutine before the test returns: cancel only signals,
// and a goroutine still live once t.TempDir()'s RemoveAll starts can write into
// the tree being removed. The join is registered before the session's Close
// cleanup so LIFO cancels after the client is gone. Callers must create any
// t.TempDir() before calling runServer, so this cleanup runs before their
// removals.
//
// io.ErrClosedPipe is that client hang-up, not a failure: NewServer's AddTool
// calls arm the SDK's debounced notifications/tools/list_changed, which fires
// 10ms later on a background context. In a test that finishes sooner the
// notification is written after the client closed its end of the pipe, the
// connection records the write error, and Run returns it from ss.Wait when that
// wins the race with cancel.
func runServer(t testing.TB, run func(context.Context, mcp.Transport) error, st mcp.Transport) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	var runErr error
	go func() {
		runErr = run(ctx, st)
		close(done)
	}()

	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
			// runErr is written before close(done), so this read is ordered.
			// It is not read on the timeout path, where the goroutine lives on.
			if runErr != nil && !errors.Is(runErr, context.Canceled) && !errors.Is(runErr, io.ErrClosedPipe) {
				t.Errorf("runServer: server.Run: %v", runErr)
			}
		case <-time.After(2 * time.Second):
			t.Error("runServer: server.Run did not return after context cancel")
		}
	})
}

// recordingTB stands in for a test's testing.TB so runServer's verdict can be
// read back instead of failing the test that drives it.
type recordingTB struct {
	testing.TB
	cleanups []func()
	errs     []string
}

func (r *recordingTB) Cleanup(f func())  { r.cleanups = append(r.cleanups, f) }
func (r *recordingTB) Error(args ...any) { r.errs = append(r.errs, fmt.Sprint(args...)) }
func (r *recordingTB) Errorf(format string, args ...any) {
	r.errs = append(r.errs, fmt.Sprintf(format, args...))
}

// finish runs the recorded cleanups last-registered first, as testing does.
func (r *recordingTB) finish() {
	for i := len(r.cleanups) - 1; i >= 0; i-- {
		r.cleanups[i]()
	}
}

func TestRunServerReportsOnlyAbnormalExits(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		wantErr string
	}{
		{"clean exit", nil, ""},
		{"context canceled", context.Canceled, ""},
		{"client closed pipe", io.ErrClosedPipe, ""},
		{"other error", io.ErrUnexpectedEOF, "runServer: server.Run: unexpected EOF"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := &recordingTB{TB: t}
			runServer(rec, func(ctx context.Context, _ mcp.Transport) error {
				<-ctx.Done()
				return tc.err
			}, nil)
			rec.finish()

			var want []string
			if tc.wantErr != "" {
				want = []string{tc.wantErr}
			}
			if strings.Join(rec.errs, "\n") != strings.Join(want, "\n") {
				t.Errorf("runServer reported %q, want %q", rec.errs, want)
			}
		})
	}
}

func TestRunServerReportsRunThatIgnoresCancel(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	rec := &recordingTB{TB: t}
	runServer(rec, func(context.Context, mcp.Transport) error {
		<-release
		return nil
	}, nil)
	rec.finish()

	want := "runServer: server.Run did not return after context cancel"
	if len(rec.errs) != 1 || rec.errs[0] != want {
		t.Errorf("runServer reported %q, want [%q]", rec.errs, want)
	}
}

func TestCreateTicket(t *testing.T) {
	session := testServer(t)

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title":       "Test ticket from MCP",
			"type":        "feature",
			"description": "Created via in-process MCP test",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}

	// Parse the JSON response to verify fields.
	text := result.Content[0].(*mcp.TextContent).Text
	var ticket map[string]any
	if err := json.Unmarshal([]byte(text), &ticket); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}

	if ticket["id"] == nil || ticket["id"] == "" {
		t.Error("ticket ID is empty")
	}
	if ticket["title"] != "Test ticket from MCP" {
		t.Errorf("title = %q, want %q", ticket["title"], "Test ticket from MCP")
	}
	if ticket["status"] != "backlog" {
		t.Errorf("status = %q, want %q", ticket["status"], "backlog")
	}
	created, _ := ticket["created"].(string)
	if created == "" || created == "0001-01-01T00:00:00Z" {
		t.Errorf("created = %q, want non-zero timestamp", created)
	}
}

func TestCreateWithRepoResolvesCentralProject(t *testing.T) {
	// A repo with no .tickets/ of its own resolves through the central store
	// config, so the ticket lands in that project's central directory.
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	repoDir := t.TempDir()
	projectDir := filepath.Join(root, "tickets", "beta")
	if err := os.MkdirAll(projectDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"beta": {Path: repoDir, Store: "central"},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}

	session := testServer(t)
	id := createTicketID(t, session, map[string]any{
		"title": "Central repo override",
		"type":  "feature",
		"repo":  repoDir,
	})

	proj, bare := ticket.ParseNamespacedID(id)
	if proj != "beta" {
		t.Errorf("id %q is not namespaced under the resolved project beta", id)
	}
	if _, err := os.Stat(filepath.Join(projectDir, bare+".md")); err != nil {
		t.Errorf("ticket %s did not land in the central project dir %s: %v", id, projectDir, err)
	}
}

func TestCreateWithRepoAcceptsConfiguredProjectName(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	working := t.TempDir()
	oldDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(working); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldDir)

	repoDir := t.TempDir()
	projectDir := filepath.Join(root, "tickets", "beta")
	pathRepo := filepath.Join(working, "beta")
	pathProjectDir := filepath.Join(root, "tickets", "path-project")
	for _, dir := range []string{projectDir, pathRepo, pathProjectDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := project.Save(project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"beta":         {Path: repoDir, Store: "central"},
			"path-project": {Path: pathRepo, Store: "central"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	session := testServer(t)
	id := createTicketID(t, session, map[string]any{
		"title": "Central project name override",
		"type":  "feature",
		"repo":  "beta",
	})

	_, bare := ticket.ParseNamespacedID(id)
	if _, err := os.Stat(filepath.Join(projectDir, bare+".md")); err != nil {
		t.Errorf("ticket %s did not land in the named central project dir %s: %v", id, projectDir, err)
	}
	if _, err := os.Stat(filepath.Join(pathProjectDir, bare+".md")); !os.IsNotExist(err) {
		t.Errorf("ticket %s followed the colliding filesystem path into %s: %v", id, pathProjectDir, err)
	}
}

func TestCreateWithRepoOnCentralStoreUsesRepoProject(t *testing.T) {
	// The shape `tk serve` runs in and the existing repo tests miss: a
	// MultiStore behind a CWD-derived default project. The repo argument names
	// a different project, and the store it resolves to takes bare IDs, so the
	// default's namespace must not reach the write.
	t.Setenv("HOME", t.TempDir())
	repoDir := t.TempDir()
	session, root := testCentralServerWithDefault(t, "alpha", "alpha", "beta")
	if err := project.Save(project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"beta": {Path: repoDir, Store: "central"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	id := createTicketID(t, session, map[string]any{
		"title": "Cross repo create",
		"type":  "feature",
		"repo":  repoDir,
	})

	proj, bare := ticket.ParseNamespacedID(id)
	if proj != "beta" {
		t.Fatalf("id %q is not namespaced under the repo's project beta", id)
	}
	if _, err := os.Stat(filepath.Join(root, "tickets", "beta", bare+".md")); err != nil {
		t.Errorf("ticket %s did not land in the repo's central project dir: %v", id, err)
	}

	viaProject := createTicketID(t, session, map[string]any{
		"title":   "Cross repo create by project",
		"type":    "feature",
		"project": "beta",
	})
	if p, _ := ticket.ParseNamespacedID(viaProject); p != proj {
		t.Errorf("repo create returned namespace %q, the same call with project returned %q", proj, p)
	}

	// A project that agrees with the repo's is not a conflict: only a
	// disagreement is refused, so this one has to write like repo alone.
	agreeing := createTicketID(t, session, map[string]any{
		"title":   "Cross repo create with agreeing project",
		"type":    "feature",
		"repo":    repoDir,
		"project": "beta",
	})
	if p, _ := ticket.ParseNamespacedID(agreeing); p != proj {
		t.Errorf("repo with an agreeing project returned namespace %q, want %q", p, proj)
	}
}

// ticket_create's repo beside a stale .tickets/, whether it names the repo by path
// or by project: the CLI's half is
// TestEntryPointsResolveTheCentralProjectBesideAStaleTicketsDir. The stale file
// shares the central ticket's ID, and a create must not touch it.
func TestCreateWithRepoLandsOnTheCentralProjectBesideAStaleTicketsDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repoDir := t.TempDir()
	session, root := testCentralServerWithDefault(t, "alpha", "alpha", "beta")
	if err := project.Save(project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"beta": {Path: repoDir, Store: "central"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	central := createTicketID(t, session, map[string]any{
		"title":   "Central copy",
		"type":    "feature",
		"project": "beta",
	})
	_, bare := ticket.ParseNamespacedID(central)
	local := filepath.Join(repoDir, ".tickets")
	if err := os.MkdirAll(local, 0o755); err != nil {
		t.Fatal(err)
	}
	stale := "---\nid: " + bare + "\nstatus: open\ntype: feature\n---\n# Stale local copy\n"
	if err := os.WriteFile(filepath.Join(local, bare+".md"), []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ name, repo string }{
		{"by path", repoDir},
		{"by name", "beta"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id := createTicketID(t, session, map[string]any{
				"title": "Created " + tc.name,
				"type":  "feature",
				"repo":  tc.repo,
			})
			proj, created := ticket.ParseNamespacedID(id)
			if proj != "beta" {
				t.Errorf("id %q is not namespaced under the repo's project beta", id)
			}
			if _, err := os.Stat(filepath.Join(root, "tickets", "beta", created+".md")); err != nil {
				t.Errorf("ticket %s did not land in the central project dir: %v", id, err)
			}

			entries, err := os.ReadDir(local)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) != 1 || entries[0].Name() != bare+".md" {
				t.Fatalf(".tickets/ holds %v, want only the stale ticket", entries)
			}
			raw, err := os.ReadFile(filepath.Join(local, bare+".md"))
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != stale {
				t.Errorf("the stale ticket file was rewritten:\n%s", raw)
			}
		})
	}
}

// A child created through another repo's path under an epic elsewhere is the
// epic's member once cross-project parents are activated: the repo route
// lands in the repo's project and the parent is read qualified from there.
func TestCreateWithRepoUnderAForeignEpic(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repoDir := t.TempDir()
	session, root := testCentralServerWithDefault(t, "alpha", "alpha", "beta")
	activateCatalog(t, root, "alpha", "beta")
	if err := project.Save(project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"beta": {Path: repoDir, Store: "central"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	epic := createTicketID(t, session, map[string]any{"title": "Alpha epic", "type": "epic", "project": "alpha"})
	child := createTicketID(t, session, map[string]any{
		"title":  "Beta child of alpha's epic",
		"type":   "feature",
		"repo":   repoDir,
		"parent": epic,
	})
	if p, _ := ticket.ParseNamespacedID(child); p != "beta" {
		t.Fatalf("child %q is not namespaced under the repo's project beta", child)
	}

	shown := showTicket(t, session, epic)
	var members []string
	for _, c := range shown["children"].([]any) {
		members = append(members, c.(map[string]any)["id"].(string))
	}
	if len(members) != 1 || members[0] != child {
		t.Errorf("epic children = %v, want the child created through the repo path", members)
	}
}

func TestCreateWithRepoRefusesASymlinkedProjectDir(t *testing.T) {
	// The central store is a git repo and git tracks symlinks, so a project
	// directory can arrive as one from another committer. MultiStore.Create
	// refuses to write through it — the ticket would land outside the store,
	// unlistable — and the repo argument, which resolves straight to a
	// FileStore, has to give the same answer as the same call by project.
	t.Setenv("HOME", t.TempDir())
	outside := t.TempDir()
	repoDir := t.TempDir()
	session, root := testCentralServerWithDefault(t, "alpha", "alpha")
	if err := os.Symlink(outside, filepath.Join(root, "tickets", "beta")); err != nil {
		t.Fatal(err)
	}
	if err := project.Save(project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"beta": {Path: repoDir, Store: "central"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name string
		args map[string]any
	}{
		{"repo", map[string]any{"title": "Through the link by repo", "type": "feature", "repo": repoDir}},
		{"project", map[string]any{"title": "Through the link by project", "type": "feature", "project": "beta"}},
	} {
		result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
			Name:      "ticket_create",
			Arguments: tc.args,
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Errorf("%s: ticket_create wrote through the symlinked project dir, want an error", tc.name)
			continue
		}
		if text := result.Content[0].(*mcp.TextContent).Text; !strings.Contains(text, "refusing to write outside the store") {
			t.Errorf("%s: error %q does not name the condition", tc.name, text)
		}
	}

	entries, err := os.ReadDir(outside)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("%v was written through the symlink into %s", entries, outside)
	}
}

func TestCreateWithRepoRejectsConflictingProject(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	repoDir := t.TempDir()
	session, root := testCentralServerWithDefault(t, "alpha", "alpha", "beta")
	if err := project.Save(project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"beta": {Path: repoDir, Store: "central"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title":   "Conflicting destination",
			"type":    "feature",
			"repo":    repoDir,
			"project": "alpha",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("expected an error for repo and project naming different projects, got %v", result.Content)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	// Named rather than matched loosely: a create that reached the store fails
	// with a message carrying both names too, and that is the state the guard
	// exists to catch before the write.
	if !strings.Contains(text, "pass one or the other") || !strings.Contains(text, "beta") || !strings.Contains(text, "alpha") {
		t.Errorf("error %q is not the conflict guard naming both projects", text)
	}
	// The refusal has to land before the write: without the guard the call
	// would succeed and put the ticket in the repo's project with the explicit
	// project ignored, which the error assertions alone would not see.
	for _, proj := range []string{"beta", "alpha"} {
		entries, err := os.ReadDir(filepath.Join(root, "tickets", proj))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".md") {
				t.Errorf("refused create still wrote %s into project %s", e.Name(), proj)
			}
		}
	}
}

func TestCreateRefusesInvalidProjectByName(t *testing.T) {
	// The tk serve shape: a MultiStore behind a CWD-derived default. A project
	// that is not a bare name was joined into the generated ID, so "alpha/b"
	// reached alpha's FileStore as "b/<id>" and was refused as a bad ticket ID
	// pointing at "the id you passed" — an ID tk generated itself.
	session, root := testCentralServerWithDefault(t, "alpha", "alpha", "beta")

	for _, bad := range []string{"alpha/b", "..", "."} {
		refused := callTool(t, session, "ticket_create", map[string]any{"title": "Bad project", "type": "feature", "project": bad})
		text := errorText(t, refused, "a create with project "+bad)
		if !strings.Contains(text, fmt.Sprintf("invalid project argument %q", bad)) {
			t.Errorf("project %q: refusal %q does not name the project argument", bad, text)
		}
		if strings.Contains(text, "the id you passed") {
			t.Errorf("project %q: refusal %q blames an id the caller never passed", bad, text)
		}
	}
	// ticket_discover resolves its destination through the same path.
	refused := callTool(t, session, "ticket_discover", map[string]any{"title": "Bad project", "finding_key": "k1", "project": "alpha/b"})
	text := errorText(t, refused, "a discover with project alpha/b")
	if !strings.Contains(text, `invalid project argument "alpha/b"`) {
		t.Errorf("discover refusal %q does not name the project argument", text)
	}
	if strings.Contains(text, "the id you passed") {
		t.Errorf("discover refusal %q blames an id the caller never passed", text)
	}
	assertNoTicketFiles(t, root)

	// The valid project, the absent one and the CWD default are untouched.
	if p, _ := ticket.ParseNamespacedID(createTicketID(t, session, map[string]any{"title": "Valid project", "type": "feature", "project": "beta"})); p != "beta" {
		t.Errorf("create with project beta landed in %q", p)
	}
	if p, _ := ticket.ParseNamespacedID(createTicketID(t, session, map[string]any{"title": "Default project", "type": "feature"})); p != "alpha" {
		t.Errorf("create with no project landed in %q, want the default alpha", p)
	}

	// The default reaches qualify without the argument's bound: a config key
	// matched by path comes back from project.ResolveName unsanitized.
	badDefault, badRoot := testCentralServerWithDefault(t, "alpha/sub", "alpha")
	refused = callTool(t, badDefault, "ticket_create", map[string]any{"title": "Bad default", "type": "feature"})
	text = errorText(t, refused, "a create under default project alpha/sub")
	if !strings.Contains(text, `invalid default project "alpha/sub"`) {
		t.Errorf("refusal %q does not name the default project", text)
	}
	if strings.Contains(text, "the id you passed") {
		t.Errorf("refusal %q blames an id the caller never passed", text)
	}
	assertNoTicketFiles(t, badRoot)
}

// assertNoTicketFiles fails the test for any ticket file under root's store.
func assertNoTicketFiles(t *testing.T, root string) {
	t.Helper()
	err := filepath.WalkDir(filepath.Join(root, "tickets"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if strings.HasSuffix(path, ".md") {
			t.Errorf("refused create still wrote %s", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestSearchRanksByRelevance(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title":       "Login crash on submit",
			"type":        "bug",
			"description": "users report a crash",
		},
	})
	session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title":       "Unrelated dashboard work",
			"type":        "feature",
			"description": "the login screen is mentioned in passing",
		},
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_search",
		Arguments: map[string]any{"query": "login crash"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var resp struct {
		Matches []map[string]any `json:"matches"`
		Total   int              `json:"total"`
	}
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	if resp.Total != 2 {
		t.Fatalf("total = %d, want 2", resp.Total)
	}
	if resp.Matches[0]["title"] != "Login crash on submit" {
		t.Errorf("first match = %q, want %q", resp.Matches[0]["title"], "Login crash on submit")
	}
	if field, _ := resp.Matches[0]["match_field"].(string); field == "" {
		t.Errorf("match_field = %q, want non-empty", resp.Matches[0]["match_field"])
	}
	if snippet, _ := resp.Matches[0]["snippet"].(string); snippet == "" {
		t.Errorf("snippet = %q, want non-empty", resp.Matches[0]["snippet"])
	}
}

func TestSearchNoMatch(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Some ticket", "type": "feature"},
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_search",
		Arguments: map[string]any{"query": "nonexistentterm"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var resp struct {
		Matches []map[string]any `json:"matches"`
		Total   int              `json:"total"`
	}
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	if resp.Total != 0 {
		t.Errorf("total = %d, want 0", resp.Total)
	}
	if len(resp.Matches) != 0 {
		t.Errorf("matches = %d, want 0", len(resp.Matches))
	}
}

// readyIDs calls ticket_ready and returns the IDs it reports, in order.
func readyIDs(t *testing.T, session *mcp.ClientSession, args map[string]any) []string {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_ready",
		Arguments: args,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_ready error: %v", result.Content)
	}
	var resp struct {
		Tickets []map[string]any `json:"tickets"`
	}
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	ids := make([]string, len(resp.Tickets))
	for i, tk := range resp.Tickets {
		ids[i], _ = tk["id"].(string)
	}
	return ids
}

// A store nobody grooms holds nothing but backlog; excluding it answered the
// "what can I pick up" tool with an empty list.
func TestReadyIncludesActionableBacklog(t *testing.T) {
	session := testServer(t)

	first := createTicketID(t, session, map[string]any{"title": "Backlog idea", "type": "feature", "priority": 1})
	second := createTicketID(t, session, map[string]any{"title": "Another backlog idea", "type": "feature", "priority": 2})

	ids := readyIDs(t, session, map[string]any{})
	want := []string{first, second}
	if len(ids) != len(want) {
		t.Fatalf("ready = %v, want %v", ids, want)
	}
	for i, id := range want {
		if ids[i] != id {
			t.Errorf("ready = %v, want %v", ids, want)
			break
		}
	}
}

func TestReadyOrdersOpenThenReadyThenBacklog(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	inProgress := createTicketID(t, session, map[string]any{"title": "In progress", "type": "feature"})
	groomed := createTicketID(t, session, map[string]any{"title": "Groomed", "type": "feature"})
	// Priority 0 backlog still sorts behind ready: status leads, priority then
	// ID order inside a status group.
	urgentBacklog := createTicketID(t, session, map[string]any{"title": "Urgent backlog", "type": "feature", "priority": 0})
	backlog := createTicketID(t, session, map[string]any{"title": "Plain backlog", "type": "feature"})

	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": inProgress, "status": "open"},
	})
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": groomed, "status": "ready"},
	})

	ids := readyIDs(t, session, map[string]any{})
	want := []string{inProgress, groomed, urgentBacklog, backlog}
	if len(ids) != len(want) {
		t.Fatalf("ready = %v, want %v", ids, want)
	}
	for i, id := range want {
		if ids[i] != id {
			t.Fatalf("ready = %v, want %v", ids, want)
		}
	}
}

func TestReadyExcludesBlockedBacklog(t *testing.T) {
	session := testServer(t)

	blocker := createTicketID(t, session, map[string]any{"title": "Blocker", "type": "feature"})
	blocked := createTicketID(t, session, map[string]any{"title": "Blocked backlog", "type": "feature"})
	session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_dep",
		Arguments: map[string]any{"id": blocked, "dep_id": blocker, "action": "add"},
	})

	ids := readyIDs(t, session, map[string]any{})
	if len(ids) != 1 || ids[0] != blocker {
		t.Errorf("ready = %v, want [%s]: a backlog ticket with an unresolved dep stays out", ids, blocker)
	}
}

// An epic derives backlog when it is childless or its children are all
// non-open, which is most epics on an ungroomed store — the shape ticket_ready
// started handing out once backlog tickets were listed.
func TestReadyExcludesBacklogEpic(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	childless := createTicketID(t, session, map[string]any{"title": "Childless epic", "type": "epic"})
	groomedEpic := createTicketID(t, session, map[string]any{"title": "Groomed epic", "type": "epic"})
	backlogChild := createTicketID(t, session, map[string]any{"title": "Backlog child", "type": "feature", "parent": groomedEpic})
	readyChild := createTicketID(t, session, map[string]any{"title": "Ready child", "type": "feature", "parent": groomedEpic})
	feature := createTicketID(t, session, map[string]any{"title": "Standalone feature", "type": "feature"})

	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": readyChild, "status": "ready"},
	})

	ids := readyIDs(t, session, map[string]any{})
	want := map[string]bool{backlogChild: true, readyChild: true, feature: true}
	if len(ids) != len(want) {
		t.Fatalf("ready = %v, want %v", ids, want)
	}
	for _, id := range ids {
		if !want[id] {
			t.Errorf("ready = %v, contains unexpected %s: an epic is not picked up directly", ids, id)
		}
	}
	for _, epic := range []string{childless, groomedEpic} {
		for _, id := range ids {
			if id == epic {
				t.Errorf("ready = %v, contains epic %s", ids, epic)
			}
		}
	}
}

// The open-deriving epic leaked before backlog tickets were listed at all; it
// closes with the same filter.
func TestReadyExcludesOpenEpic(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	epic := createTicketID(t, session, map[string]any{"title": "Active epic", "type": "epic"})
	child := createTicketID(t, session, map[string]any{"title": "Open child", "type": "feature", "parent": epic})

	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": child, "status": "open"},
	})

	ids := readyIDs(t, session, map[string]any{})
	if len(ids) != 1 || ids[0] != child {
		t.Errorf("ready = %v, want [%s]: the epic stays out, its open child does not", ids, child)
	}
}

func TestReadyReturnsSummaryShape(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	create, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title":       "Ready with body",
			"type":        "feature",
			"description": "a lengthy description that should not appear",
			"acceptance":  "criteria that should not appear",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	var created map[string]any
	json.Unmarshal([]byte(create.Content[0].(*mcp.TextContent).Text), &created)
	id, _ := created["id"].(string)

	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": id, "status": "ready"},
	})

	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_add_note",
		Arguments: map[string]any{"id": id, "text": "a note that should not appear"},
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_ready",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var resp struct {
		Tickets []map[string]any `json:"tickets"`
	}
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	tickets := resp.Tickets
	if len(tickets) != 1 {
		t.Fatalf("expected 1 ready ticket, got %d", len(tickets))
	}
	for _, field := range []string{"description", "acceptance_criteria", "design", "test_results", "notes"} {
		if _, ok := tickets[0][field]; ok {
			t.Errorf("ready ticket should omit %q, got %v", field, tickets[0][field])
		}
	}
	if tickets[0]["title"] != "Ready with body" {
		t.Errorf("title = %q, want summary fields present", tickets[0]["title"])
	}
}

// frontierTickets calls ticket_frontier and returns the tickets it reports.
func frontierTickets(t *testing.T, session *mcp.ClientSession, args map[string]any) []map[string]any {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_frontier",
		Arguments: args,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_frontier error: %v", result.Content)
	}
	var payload struct {
		Tickets []map[string]any `json:"tickets"`
	}
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &payload)
	return payload.Tickets
}

// frontierIDs calls ticket_frontier and returns the IDs it reports.
func frontierIDs(t *testing.T, session *mcp.ClientSession, args map[string]any) []string {
	t.Helper()
	tickets := frontierTickets(t, session, args)
	ids := make([]string, len(tickets))
	for i, tk := range tickets {
		ids[i], _ = tk["id"].(string)
	}
	return ids
}

func TestFrontierExcludesBlockedAndNonReady(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	unblocked := createTicketID(t, session, map[string]any{"title": "Unblocked", "type": "feature"})
	blocker := createTicketID(t, session, map[string]any{"title": "Blocker", "type": "feature"})
	blocked := createTicketID(t, session, map[string]any{"title": "Blocked", "type": "feature"})
	inProgress := createTicketID(t, session, map[string]any{"title": "In progress", "type": "feature"})
	// A backlog ticket is left as created — it must not reach the frontier.
	createTicketID(t, session, map[string]any{"title": "Backlog", "type": "feature"})

	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_dep",
		Arguments: map[string]any{"id": blocked, "dep_id": blocker, "action": "add"},
	})
	for _, id := range []string{unblocked, blocker, blocked} {
		session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "ticket_edit",
			Arguments: map[string]any{"id": id, "status": "ready"},
		})
	}
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": inProgress, "status": "open"},
	})

	// The frontier is the groomed set alone, so it stays distinguishable from
	// ticket_ready, which also hands out open and backlog tickets.
	frontier := frontierTickets(t, session, map[string]any{})
	want := map[string]bool{unblocked: true, blocker: true}
	if len(frontier) != len(want) {
		t.Fatalf("frontier = %v, want %v", frontier, want)
	}
	for _, tk := range frontier {
		id, _ := tk["id"].(string)
		if !want[id] {
			t.Errorf("frontier contains unexpected ticket %s: %v", id, frontier)
		}
		if tk["status"] != "ready" {
			t.Errorf("frontier ticket %s has status %v, want ready", id, tk["status"])
		}
	}
}

func TestFrontierPicksUpFlippedDep(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	blocker := createTicketID(t, session, map[string]any{"title": "Blocker", "type": "feature"})
	blocked := createTicketID(t, session, map[string]any{"title": "Blocked", "type": "feature"})
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_dep",
		Arguments: map[string]any{"id": blocked, "dep_id": blocker, "action": "add"},
	})
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": blocked, "status": "ready"},
	})
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": blocker, "status": "open"},
	})

	if ids := frontierIDs(t, session, map[string]any{}); len(ids) != 0 {
		t.Fatalf("frontier = %v, want empty while the dep is open", ids)
	}

	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": blocker, "status": "done"},
	})

	ids := frontierIDs(t, session, map[string]any{})
	if len(ids) != 1 || ids[0] != blocked {
		t.Errorf("frontier = %v, want [%s] after the dep flipped to done", ids, blocked)
	}
}

func TestFrontierScopedToExplicitProject(t *testing.T) {
	session, _ := testCentralServerWithDefault(t, "alpha", "alpha", "beta")
	ctx := context.Background()

	for _, proj := range []string{"alpha", "beta"} {
		id := createTicketID(t, session, map[string]any{"title": "Ready " + proj, "type": "feature", "project": proj})
		session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "ticket_edit",
			Arguments: map[string]any{"id": id, "status": "ready"},
		})
	}

	ids := frontierIDs(t, session, map[string]any{"project": "beta"})
	if len(ids) != 1 {
		t.Fatalf("frontier = %v, want 1 ticket for project beta", ids)
	}
	if !strings.HasPrefix(ids[0], "beta/") {
		t.Errorf("frontier id = %q, want a beta/ ticket", ids[0])
	}
}

func TestListDefaultStatusSet(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create one ticket per status (ticket_create always starts in backlog).
	statuses := []string{"backlog", "ready", "open", "done", "closed"}
	idByStatus := map[string]string{}
	for _, status := range statuses {
		id := createTicketID(t, session, map[string]any{
			"title": "Item " + status,
			"type":  "feature",
		})
		if status != "backlog" {
			editStatus(t, session, id, status)
		}
		idByStatus[status] = id
	}

	// Default list should include the four non-closed statuses and exclude closed.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	json.Unmarshal([]byte(text), &resp)
	ids := listIDs(resp)
	for _, status := range []string{"backlog", "ready", "open", "done"} {
		if !ids[idByStatus[status]] {
			t.Errorf("default ticket_list should include %s ticket %q, got %v", status, idByStatus[status], ids)
		}
	}
	if ids[idByStatus["closed"]] {
		t.Errorf("default ticket_list should exclude closed ticket %q, got %v", idByStatus["closed"], ids)
	}
	if total, _ := resp["total"].(float64); int(total) != 4 {
		t.Errorf("total = %v, want 4", resp["total"])
	}
}

func TestListParentExcludesClosedByDefault(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	parentID := createTicketID(t, session, map[string]any{
		"title": "Parent epic",
		"type":  "epic",
	})

	// Create one child per status spanning the full set.
	statuses := []string{"closed", "done", "backlog", "ready", "open"}
	childByStatus := map[string]string{}
	for _, status := range statuses {
		id := createTicketID(t, session, map[string]any{
			"title":  "Child " + status,
			"type":   "feature",
			"parent": parentID,
		})
		editStatus(t, session, id, status)
		childByStatus[status] = id
	}

	// Default list by parent should return the 4 non-closed children.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"parent": parentID},
	})
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	if total, _ := resp["total"].(float64); int(total) != 4 {
		t.Errorf("total = %v, want 4", resp["total"])
	}
	for _, tk := range resp["tickets"].([]any) {
		if tk.(map[string]any)["status"] == "closed" {
			t.Errorf("default parent list should not include closed children, got %v", tk)
		}
	}
	ids := listIDs(resp)
	for _, status := range []string{"done", "backlog", "ready", "open"} {
		if !ids[childByStatus[status]] {
			t.Errorf("default parent list should include %s child %q, got %v", status, childByStatus[status], ids)
		}
	}
	if ids[childByStatus["closed"]] {
		t.Errorf("default parent list should exclude closed child %q, got %v", childByStatus["closed"], ids)
	}

	// Sanity: explicit status=closed still returns exactly the closed child.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"parent": parentID, "status": "closed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var closedResp map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &closedResp)
	closedTickets := closedResp["tickets"].([]any)
	if len(closedTickets) != 1 {
		t.Fatalf("status=closed should return 1 child, got %d", len(closedTickets))
	}
	if closedTickets[0].(map[string]any)["id"] != childByStatus["closed"] {
		t.Errorf("status=closed returned %v, want %q", closedTickets[0], childByStatus["closed"])
	}
}

// editStatus sets a ticket's status via ticket_edit.
func editStatus(t *testing.T, session *mcp.ClientSession, id, status string) {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": id, "status": status},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit to status %q error: %v", status, result.Content)
	}
}

// listIDs collects the ids of tickets in a ticket_list response.
func listIDs(resp map[string]any) map[string]bool {
	ids := map[string]bool{}
	for _, tk := range resp["tickets"].([]any) {
		ids[tk.(map[string]any)["id"].(string)] = true
	}
	return ids
}

func TestListFilterByStatus(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a backlog ticket.
	session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Backlog item",
			"type":  "feature",
		},
	})

	// Explicit status filter should include it.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"status": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	json.Unmarshal([]byte(text), &resp)
	tickets := resp["tickets"].([]any)
	if len(tickets) != 1 {
		t.Errorf("ticket_list with status=backlog should return 1, got %d", len(tickets))
	}
}

func TestEditStatus(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a ticket (defaults to backlog).
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Status edit test",
			"type":  "feature",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	// Edit status to open.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":     id,
			"status": "open",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	var edited map[string]any
	json.Unmarshal([]byte(text), &edited)
	if edited["status"] != "open" {
		t.Errorf("status after edit = %q, want open", edited["status"])
	}

	// Invalid status should fail.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":     id,
			"status": "invalid",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Error("editing to invalid status should return error")
	}
}

func TestDeleteTicket(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a ticket to delete.
	id := createTicketID(t, session, map[string]any{
		"title": "Delete me",
		"type":  "feature",
	})

	// Delete it and verify the response confirms the resolved ID.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_delete",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_delete error: %v", result.Content)
	}
	var resp map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	if resp["deleted"] != id {
		t.Errorf("deleted = %q, want %q", resp["deleted"], id)
	}

	// Showing the deleted ticket should now return an error result.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Error("ticket_show on deleted ticket should return an error")
	}
}

func TestDeleteNonexistent(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_delete",
		Arguments: map[string]any{"id": "does-not-exist-0000"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Error("ticket_delete on nonexistent ID should return an error")
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "ticket not found") {
		t.Errorf("error message = %q, want substring %q", text, "ticket not found")
	}
}

func TestAddNotePreservesNewlines(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a ticket.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Note test", "type": "feature"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	// Add a note with double newlines.
	noteText := "## Triage\n\n**Risk:** low\n\n**Scope:** single task"
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_add_note",
		Arguments: map[string]any{"id": id, "text": noteText},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("add_note error: %v", result.Content)
	}

	// Read the ticket back and check notes.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	notes, ok := shown["notes"].([]any)
	if !ok {
		t.Fatalf("notes is not an array: %T", shown["notes"])
	}
	if len(notes) != 1 {
		t.Errorf("expected 1 note, got %d", len(notes))
		for i, n := range notes {
			note := n.(map[string]any)
			t.Logf("  note[%d]: %q", i, note["text"])
		}
	}
	if len(notes) > 0 {
		note := notes[0].(map[string]any)
		if note["text"] != noteText {
			t.Errorf("note text = %q, want %q", note["text"], noteText)
		}
	}
}

func TestAddMultipleNotes(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a ticket.
	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Multi note test", "type": "feature"},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	// Add first note with ## headings and blank lines.
	note1 := "## Triage\n\n**Risk:** low\n\n**Scope:** single task\n\n**Key decisions:**\n- Decision one (human)\n- Decision two (human)"
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_add_note",
		Arguments: map[string]any{"id": id, "text": note1},
	})

	// Add second note.
	note2 := "## Spec\n\n**Scope:**\n- In: feature A\n- Out: feature B"
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_add_note",
		Arguments: map[string]any{"id": id, "text": note2},
	})

	// Read back.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	notes, _ := shown["notes"].([]any)
	if len(notes) != 2 {
		t.Errorf("expected 2 notes, got %d", len(notes))
		for i, n := range notes {
			note := n.(map[string]any)
			t.Logf("  note[%d]: %q", i, note["text"])
		}
	}
	if len(notes) >= 1 {
		n := notes[0].(map[string]any)
		if n["text"] != note1 {
			t.Errorf("note[0] text mismatch\ngot:  %q\nwant: %q", n["text"], note1)
		}
	}
	if len(notes) >= 2 {
		n := notes[1].(map[string]any)
		if n["text"] != note2 {
			t.Errorf("note[1] text mismatch\ngot:  %q\nwant: %q", n["text"], note2)
		}
	}
}

func TestEditBodyFields(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a ticket.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Edit body test", "type": "feature"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	// Edit with description, design, and acceptance.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":          id,
			"description": "Updated description text",
			"design":      "The design plan",
			"acceptance":  "When X, the system shall Y",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}

	// Read back and verify all three fields persisted.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	if shown["description"] != "Updated description text" {
		t.Errorf("description = %q, want %q", shown["description"], "Updated description text")
	}
	if shown["design"] != "The design plan" {
		t.Errorf("design = %q, want %q", shown["design"], "The design plan")
	}
	if shown["acceptance_criteria"] != "When X, the system shall Y" {
		t.Errorf("acceptance = %q, want %q", shown["acceptance_criteria"], "When X, the system shall Y")
	}

	// Edit with test_results.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":           id,
			"test_results": "- [x] All tests pass\n- [x] No regressions",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit test_results error: %v", result.Content)
	}

	// Read back and verify test_results persisted alongside other fields.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	json.Unmarshal([]byte(text), &shown)

	if shown["test_results"] != "- [x] All tests pass\n- [x] No regressions" {
		t.Errorf("test_results = %q, want %q", shown["test_results"], "- [x] All tests pass\n- [x] No regressions")
	}
	// Verify earlier fields weren't clobbered.
	if shown["description"] != "Updated description text" {
		t.Errorf("description clobbered: %q", shown["description"])
	}
	if shown["design"] != "The design plan" {
		t.Errorf("design clobbered: %q", shown["design"])
	}
}

// TestEditAcceptanceReplacesMergedSection pins the write side of the merged
// acceptance section: an edit replaces every `## Acceptance*` block with the new
// criteria under one heading, so the later block is neither dropped from the
// read nor left behind as a stale duplicate heading.
func TestEditAcceptanceReplacesMergedSection(t *testing.T) {
	session, dir := testServerDir(t)
	ctx := context.Background()

	id := createTicketID(t, session, map[string]any{
		"title": "Merged acceptance section",
		"type":  "feature",
		"acceptance": "- First check.\n  verify: /bin/echo first\n\n" +
			"## Acceptance Notes\n\n- Second check.\n  verify: /bin/echo second\n",
	})

	showCriteria := func() []ticket.Criterion {
		t.Helper()
		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "ticket_show",
			Arguments: map[string]any{"id": id},
		})
		if err != nil {
			t.Fatal(err)
		}
		var shown map[string]any
		if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &shown); err != nil {
			t.Fatalf("invalid JSON response: %v", err)
		}
		acceptance, _ := shown["acceptance_criteria"].(string)
		return ticket.ParseCriteria(acceptance)
	}
	countHeadings := func() int {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, id+".md"))
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(raw), "## Acceptance")
	}

	// The edit is only exercised if create stored both blocks verbatim.
	if criteria := showCriteria(); len(criteria) != 2 {
		t.Fatalf("before the edit ticket_show reported %d criteria, want 2: %+v", len(criteria), criteria)
	}
	if count := countHeadings(); count != 2 {
		t.Fatalf("before the edit the stored body carries %d Acceptance headings, want 2", count)
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":         id,
			"acceptance": "- Replacement check.\n  verify: /bin/echo replacement\n",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit error: %v", result.Content)
	}

	criteria := showCriteria()
	if len(criteria) != 1 || criteria[0].Text != "Replacement check." {
		t.Fatalf("acceptance criteria = %+v, want only the replacement", criteria)
	}
	if count := countHeadings(); count != 1 {
		t.Errorf("stored body carries %d Acceptance headings, want 1", count)
	}
}

func TestCreateTicketWithBranch(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title":  "Branch test",
			"type":   "feature",
			"branch": "feature/branch-test",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var ticket map[string]any
	if err := json.Unmarshal([]byte(text), &ticket); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}

	if ticket["branch"] != "feature/branch-test" {
		t.Errorf("branch = %q, want %q", ticket["branch"], "feature/branch-test")
	}
}

func TestEditTicketBranch(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a ticket without branch.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Edit branch test", "type": "feature"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	// Branch should be absent.
	if created["branch"] != nil && created["branch"] != "" {
		t.Errorf("expected no branch on create, got %q", created["branch"])
	}

	// Edit to set branch.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":     id,
			"branch": "fix/edit-branch",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}

	// Read back and verify.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	if shown["branch"] != "fix/edit-branch" {
		t.Errorf("branch = %q, want %q", shown["branch"], "fix/edit-branch")
	}
}

func TestCreateTicketMissingTitle(t *testing.T) {
	session := testServer(t)

	_, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{},
	})
	if err == nil {
		t.Error("expected error for missing title")
	}
}

func TestEditDesignWithMarkdownHeadings(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Design heading test", "type": "feature"},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	designContent := "## Overview\n\nThis is the overview.\n\n## Architecture\n\nThree-layer design.\n\n## Data Model\n\nUser table with fields."
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": id, "design": designContent},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}

	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	if shown["design"] != designContent {
		t.Errorf("design with headings truncated\ngot:  %q\nwant: %q", shown["design"], designContent)
	}
}

func TestEditDesignLongLine(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Long line test", "type": "feature"},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	longLine := strings.Repeat("x", 70000)
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": id, "design": longLine},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}

	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("show error after long line: %v", result.Content)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	design, _ := shown["design"].(string)
	if len(design) != len(longLine) {
		t.Errorf("design length = %d, want %d", len(design), len(longLine))
	}
}

func TestListEmptyReturnsArray(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// List with a filter that matches nothing.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"tag": "nonexistent-tag"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_list error: %v", result.Content)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	if err := json.Unmarshal([]byte(text), &resp); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	tickets, ok := resp["tickets"].([]any)
	if !ok {
		t.Fatalf("tickets field is not an array: %T", resp["tickets"])
	}
	if len(tickets) != 0 {
		t.Errorf("expected 0 tickets, got %d", len(tickets))
	}
	if resp["total"] != float64(0) {
		t.Errorf("total = %v, want 0", resp["total"])
	}
}

func TestListReturnsSummaryFields(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a ticket with body content.
	session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title":       "Summary field test",
			"type":        "feature",
			"description": "A long description that should not appear in list",
			"design":      "Design content excluded from list",
			"acceptance":  "AC excluded from list",
		},
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"status": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	json.Unmarshal([]byte(text), &resp)

	tickets := resp["tickets"].([]any)
	if len(tickets) != 1 {
		t.Fatalf("expected 1 ticket, got %d", len(tickets))
	}
	tk := tickets[0].(map[string]any)

	// Summary fields present.
	if tk["id"] == nil || tk["id"] == "" {
		t.Error("missing id")
	}
	if tk["title"] != "Summary field test" {
		t.Errorf("title = %q, want %q", tk["title"], "Summary field test")
	}
	if tk["type"] != "feature" {
		t.Errorf("type = %q, want %q", tk["type"], "feature")
	}
	if tk["status"] == nil {
		t.Error("missing status")
	}

	// Body fields absent.
	for _, field := range []string{"description", "design", "acceptance_criteria", "test_results", "notes"} {
		if tk[field] != nil {
			t.Errorf("list response should not include %q, got %v", field, tk[field])
		}
	}
}

func TestListPagination(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create 5 tickets.
	for i := 0; i < 5; i++ {
		_, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "ticket_create",
			Arguments: map[string]any{
				"title": fmt.Sprintf("Pagination ticket %d", i),
				"type":  "feature",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// List with limit=2.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"limit": 2, "status": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	json.Unmarshal([]byte(text), &resp)

	tickets := resp["tickets"].([]any)
	if len(tickets) != 2 {
		t.Errorf("expected 2 tickets, got %d", len(tickets))
	}
	if resp["total"] != float64(5) {
		t.Errorf("total = %v, want 5", resp["total"])
	}
	if resp["limit"] != float64(2) {
		t.Errorf("limit = %v, want 2", resp["limit"])
	}

	// List with offset=3, limit=10, under the first page's token.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"offset": 3, "limit": 10, "status": "backlog", "snapshot": resp["snapshot"]},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	json.Unmarshal([]byte(text), &resp)

	tickets = resp["tickets"].([]any)
	if len(tickets) != 2 {
		t.Errorf("expected 2 tickets (5 total, offset 3), got %d", len(tickets))
	}
	if resp["offset"] != float64(3) {
		t.Errorf("offset = %v, want 3", resp["offset"])
	}

	// List with limit=0 (unlimited).
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"limit": 0, "status": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	json.Unmarshal([]byte(text), &resp)

	tickets = resp["tickets"].([]any)
	if len(tickets) != 5 {
		t.Errorf("limit=0 should return all, got %d", len(tickets))
	}
}

func TestListDefaultLimitUnderCap(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create 3 tickets (under default limit).
	for i := range 3 {
		session.CallTool(ctx, &mcp.CallToolParams{
			Name: "ticket_create",
			Arguments: map[string]any{
				"title": fmt.Sprintf("Default limit ticket %d", i),
				"type":  "feature",
			},
		})
	}

	// List without explicit limit — should use default (50), return all 3.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"status": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	json.Unmarshal([]byte(text), &resp)

	tickets := resp["tickets"].([]any)
	if len(tickets) != 3 {
		t.Errorf("expected 3 tickets, got %d", len(tickets))
	}
	if resp["limit"] != float64(50) {
		t.Errorf("default limit = %v, want 50", resp["limit"])
	}
}

func TestListDefaultLimitCapsResults(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create 55 tickets to exceed the default limit of 50.
	// Titles vary in the first three non-stopword tokens so each ticket gets a
	// distinct slug; without this the 4-hex collision tail plus rapid-fire
	// creation caused occasional collision-exhaustion failures in Create.
	for i := range 55 {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: "ticket_create",
			Arguments: map[string]any{
				"title": fmt.Sprintf("alpha %d beta gamma", i),
				"type":  "feature",
			},
		})
		if err != nil {
			t.Fatalf("create %d: %v", i, err)
		}
		if result.IsError {
			t.Fatalf("create %d: tool error %v", i, result.Content)
		}
	}

	// List without explicit limit — should cap at 50.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"status": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	json.Unmarshal([]byte(text), &resp)

	tickets := resp["tickets"].([]any)
	if len(tickets) != 50 {
		t.Errorf("expected 50 tickets (capped), got %d", len(tickets))
	}
	if resp["total"] != float64(55) {
		t.Errorf("total = %v, want 55", resp["total"])
	}
}

func TestCreateTicketRemoteRepo(t *testing.T) {
	// Set up an alternate repo owning its own central project.
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	altDir := t.TempDir()
	altTicketsDir := filepath.Join(root, "tickets", "alt")
	if err := os.MkdirAll(altTicketsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"alt": {Path: altDir, Store: "central"},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}

	session := testServer(t)
	ctx := context.Background()

	// Create a ticket targeting the alternate repo.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Remote repo ticket",
			"type":  "feature",
			"repo":  altDir,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}

	// Verify ticket landed in the alternate directory.
	entries, err := os.ReadDir(altTicketsDir)
	if err != nil {
		t.Fatal(err)
	}
	mdFiles := 0
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".md") {
			mdFiles++
		}
	}
	if mdFiles != 1 {
		t.Errorf("expected 1 .md file in alt repo, got %d", mdFiles)
	}

	// Verify the server's default store is unaffected.
	listResult, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := listResult.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	json.Unmarshal([]byte(text), &resp)
	tickets := resp["tickets"].([]any)
	if len(tickets) != 0 {
		t.Errorf("expected 0 tickets in default store, got %d", len(tickets))
	}

	// Create a ticket without repo — should land in default store.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Default store ticket",
			"type":  "feature",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("default create error: %v", result.Content)
	}

	listResult, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"status": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text = listResult.Content[0].(*mcp.TextContent).Text
	json.Unmarshal([]byte(text), &resp)
	tickets = resp["tickets"].([]any)
	if len(tickets) != 1 {
		t.Errorf("expected 1 ticket in default store, got %d", len(tickets))
	}
}

func TestCreateTicketRemoteRepoNotFound(t *testing.T) {
	// A repo owning no central project, sandboxed HOME included so the
	// resolution cannot match one of the machine's own.
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	working := t.TempDir()
	if err := project.Save(project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"known": {Path: working, Store: "central"},
		},
	}); err != nil {
		t.Fatal(err)
	}
	oldDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(working); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(oldDir)
	noStoreDir := t.TempDir()

	session := testServer(t)
	for _, repo := range []string{noStoreDir, "missing-project"} {
		t.Run(repo, func(t *testing.T) {
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name: "ticket_create",
				Arguments: map[string]any{
					"title": "Should fail",
					"type":  "feature",
					"repo":  repo,
				},
			})
			if err != nil {
				t.Fatal(err)
			}
			if !result.IsError {
				t.Errorf("expected an error for unknown repo value %q", repo)
			}
			text := result.Content[0].(*mcp.TextContent).Text
			wants := []string{repo}
			if repo == noStoreDir {
				wants = append(wants, "no ticket store found", "tk init")
			} else {
				wants = append(wants, "neither a registered project name nor a directory")
			}
			for _, want := range wants {
				if !strings.Contains(text, want) {
					t.Errorf("error message = %q, want substring %q", text, want)
				}
			}
		})
	}
}

func TestCreateTicketRemoteRepoNamesALegacyTicketsDir(t *testing.T) {
	// A repo still holding a .tickets/ is told where those tickets are rather
	// than having the directory written to, and nothing in it is touched.
	t.Setenv("HOME", t.TempDir())
	if err := project.Save(project.Config{CentralRoot: t.TempDir()}); err != nil {
		t.Fatal(err)
	}
	repoDir := t.TempDir()
	legacy := filepath.Join(repoDir, ".tickets")
	if err := os.MkdirAll(legacy, 0o755); err != nil {
		t.Fatal(err)
	}

	session := testServer(t)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Should fail",
			"type":  "feature",
			"repo":  repoDir,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Error("expected an error for a repo holding only a .tickets/")
	}
	text := result.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{legacy, "tk init"} {
		if !strings.Contains(text, want) {
			t.Errorf("error message = %q, want substring %q", text, want)
		}
	}
	entries, err := os.ReadDir(legacy)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf(".tickets/ holds %v, want nothing written into it", entries)
	}
}

func TestCreateTicketRemoteRepoWarnsUnregisteredProject(t *testing.T) {
	// The CLI lists and writes an unregistered central project, warning as it
	// goes; this surface reported the same repo as having no store at all, so
	// one repo gave two answers. The warning rides on the response because
	// stderr here is the server's log, not something the caller reads.
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	repoDir := t.TempDir()
	if err := project.Save(project.Config{CentralRoot: root}); err != nil {
		t.Fatal(err)
	}
	strayDir := filepath.Join(root, "tickets", filepath.Base(repoDir))
	if err := os.MkdirAll(strayDir, 0o755); err != nil {
		t.Fatal(err)
	}

	session := testServer(t)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Into an unregistered project",
			"type":  "feature",
			"repo":  repoDir,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("tool returned error: %v", result.Content)
	}

	var resp map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	warning, _ := resp["unregistered_warning"].(string)
	for _, want := range []string{filepath.Base(repoDir), "tk init"} {
		if !strings.Contains(warning, want) {
			t.Errorf("unregistered_warning = %q, want substring %q", warning, want)
		}
	}
	id, _ := resp["id"].(string)
	_, bare := ticket.ParseNamespacedID(id)
	if _, err := os.Stat(filepath.Join(strayDir, bare+".md")); err != nil {
		t.Errorf("ticket %s did not land in the unregistered project dir %s: %v", id, strayDir, err)
	}
}

func TestCreateTicketRemoteRepoRefusesATraversingProjectName(t *testing.T) {
	// A project name resolved from a config path mapping is the config map key
	// verbatim, and the shared config arrives over git from other machines.
	// filepath.Join cleans the traversal rather than failing, so an unbounded
	// name steers this write out of the central root.
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	repoDir := t.TempDir()
	cfg := project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"../escaped": {Path: repoDir, Store: "central"},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}

	session := testServer(t)
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Should fail",
			"type":  "feature",
			"repo":  repoDir,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("expected a refusal for a project name that leaves the store, got %v", result.Content)
	}
	escaped := filepath.Join(root, "escaped")
	if _, err := os.Stat(escaped); !os.IsNotExist(err) {
		t.Errorf("a ticket directory was created outside the central tickets root at %s: %v", escaped, err)
	}
}

func TestCreateExtraFields(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Extra fields create",
			"type":  "feature",
			"set":   map[string]any{"env": "staging", "team": "backend"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("create error: %v", result.Content)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var tk map[string]any
	json.Unmarshal([]byte(text), &tk)

	if tk["env"] != "staging" {
		t.Errorf("env = %q, want staging", tk["env"])
	}
	if tk["team"] != "backend" {
		t.Errorf("team = %q, want backend", tk["team"])
	}
}

func TestEditExtraFields(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	// Create a ticket.
	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Extra edit test", "type": "feature"},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	// Set extra fields.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":  id,
			"set": map[string]any{"env": "prod", "region": "us-east"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}

	// Show and verify.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	if shown["env"] != "prod" {
		t.Errorf("env = %q, want prod", shown["env"])
	}
	if shown["region"] != "us-east" {
		t.Errorf("region = %q, want us-east", shown["region"])
	}

	// Update one, remove another.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":  id,
			"set": map[string]any{"env": "staging", "region": ""},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}

	// Show and verify update/remove.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	text = result.Content[0].(*mcp.TextContent).Text
	var shown2 map[string]any
	json.Unmarshal([]byte(text), &shown2)

	if shown2["env"] != "staging" {
		t.Errorf("env = %q, want staging", shown2["env"])
	}
	if _, exists := shown2["region"]; exists {
		t.Errorf("region should be removed, got %v", shown2["region"])
	}
}

func TestInboxSurfacesParkedQuestion(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Parked run", "type": "feature"},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	// Park the run the way a runner does: open, with the question it halted on.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":     id,
			"status": "open",
			"set":    map[string]any{"question": "Which store wins?"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}

	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_inbox",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("inbox error: %v", result.Content)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	var resp struct {
		Items []map[string]any `json:"items"`
	}
	json.Unmarshal([]byte(text), &resp)
	items := resp.Items

	if len(items) != 1 {
		t.Fatalf("expected 1 inbox item, got %d: %s", len(items), text)
	}
	if items[0]["action"] != "blocked" {
		t.Errorf("action = %v, want blocked", items[0]["action"])
	}
	if items[0]["detail"] != "Which store wins?" {
		t.Errorf("detail = %v, want the question", items[0]["detail"])
	}
}

// ticket_create and ticket_edit take the same extra-field values, YAML
// punctuation included, and refuse the same ones with nothing written.
func TestExtraFieldValuesOnCreateAndEdit(t *testing.T) {
	session := testServer(t)
	id := createTicketID(t, session, map[string]any{"title": "Edited", "type": "feature"})

	for _, value := range []string{"2026-12-25T01:02:03.000Z", `{"move":"keep","was":["a=b", null]}`, "- foo", "a: b #c", " padded ", "null"} {
		created := createTicketID(t, session, map[string]any{"title": "Created", "type": "feature", "set": map[string]any{"memo": value}})
		callObject(t, session, "ticket_edit", map[string]any{"id": id, "set": map[string]any{"memo": value}})
		for _, tk := range []string{created, id} {
			if got := callObject(t, session, "ticket_show", map[string]any{"id": tk})["memo"]; got != value {
				t.Errorf("%s memo = %#v, want %q", tk, got, value)
			}
		}
	}

	list := map[string]any{"limit": 0}
	before, total := callObject(t, session, "ticket_show", map[string]any{"id": id}), callObject(t, session, "ticket_list", list)["total"]
	for _, value := range []string{"line\nparent: x", "line\rbreak", "tab\there", "bell\x07", "delete\x7f"} {
		set := map[string]any{"other": "fine", "memo": value}
		for name, args := range map[string]map[string]any{
			"ticket_create": {"title": "Refused", "type": "feature", "set": set},
			"ticket_edit":   {"id": id, "title": "Refused", "set": set},
		} {
			if text := errorText(t, callTool(t, session, name, args), name); !strings.Contains(text, "non-printable character") {
				t.Errorf("%s with %q: %s", name, value, text)
			}
		}
	}
	if after := callObject(t, session, "ticket_show", map[string]any{"id": id}); !reflect.DeepEqual(after, before) {
		t.Errorf("refused edits changed the ticket:\ngot  %v\nwant %v", after, before)
	}
	if after := callObject(t, session, "ticket_list", list)["total"]; after != total || total == nil {
		t.Errorf("refused creates left %v tickets, want %v", after, total)
	}
}

func TestShowExtraFields(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Show extra test",
			"type":  "feature",
			"set":   map[string]any{"env": "dev"},
		},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	if shown["env"] != "dev" {
		t.Errorf("env = %q, want dev", shown["env"])
	}
}

func TestEditOutputs(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Outputs edit test", "type": "feature"},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":      id,
			"outputs": map[string]any{"branch": "feature-x", "commit": "abc1234"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}

	// ticket_show returns outputs as a nested object, not flattened like extras.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	text = result.Content[0].(*mcp.TextContent).Text
	var shown map[string]any
	json.Unmarshal([]byte(text), &shown)

	outputs, ok := shown["outputs"].(map[string]any)
	if !ok {
		t.Fatalf("outputs missing from show response: %s", text)
	}
	if outputs["branch"] != "feature-x" || outputs["commit"] != "abc1234" {
		t.Errorf("outputs = %v, want branch=feature-x commit=abc1234", outputs)
	}

	// Empty value removes the key.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":      id,
			"outputs": map[string]any{"commit": ""},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	var edited map[string]any
	json.Unmarshal([]byte(text), &edited)

	outputs = edited["outputs"].(map[string]any)
	if _, exists := outputs["commit"]; exists {
		t.Errorf("commit should be removed, got %v", outputs)
	}
	if outputs["branch"] != "feature-x" {
		t.Errorf("branch = %v, want feature-x", outputs["branch"])
	}
}

func TestDepCargo(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	id := createTicketID(t, session, map[string]any{"title": "Cargo dependent", "type": "feature"})
	depID := createTicketID(t, session, map[string]any{"title": "Cargo blocker", "type": "feature"})
	bareID := createTicketID(t, session, map[string]any{"title": "Bare blocker", "type": "feature"})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_dep",
		Arguments: map[string]any{
			"id": id, "dep_id": depID, "action": "add",
			"cargo": "event schema: the ingest table",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_dep error: %v", result.Content)
	}
	var tk map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &tk)
	cargo, ok := tk["dep_cargo"].(map[string]any)
	if !ok {
		t.Fatalf("dep_cargo missing from response: %v", tk)
	}
	if cargo[depID] != "event schema: the ingest table" {
		t.Errorf("dep_cargo[%s] = %v, want the cargo", depID, cargo[depID])
	}

	// A dep added without cargo leaves the map untouched.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_dep",
		Arguments: map[string]any{"id": id, "dep_id": bareID, "action": "add"},
	})
	var bare map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &bare)
	cargo, _ = bare["dep_cargo"].(map[string]any)
	if len(cargo) != 1 || cargo[depID] == nil {
		t.Errorf("dep_cargo = %v, want only the annotated edge", cargo)
	}

	// Removing the dep drops its cargo.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_dep",
		Arguments: map[string]any{"id": id, "dep_id": depID, "action": "remove"},
	})
	var removed map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &removed)
	if _, exists := removed["dep_cargo"]; exists {
		t.Errorf("dep_cargo = %v, want omitted after the dep was removed", removed["dep_cargo"])
	}
}

func TestDepCargoRejectsInvalid(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	id := createTicketID(t, session, map[string]any{"title": "Cargo dependent", "type": "feature"})
	depID := createTicketID(t, session, map[string]any{"title": "Cargo blocker", "type": "feature"})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_dep",
		Arguments: map[string]any{
			"id": id, "dep_id": depID, "action": "add",
			"cargo": "two\nlines",
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Errorf("expected an error result for cargo containing a newline: %v", result.Content)
	}
}

func TestEditToDonePopulatesBranchOutput(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Done outputs test", "type": "feature", "branch": "feature-x"},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": id, "status": "done"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("edit error: %v", result.Content)
	}
	text = result.Content[0].(*mcp.TextContent).Text
	var edited map[string]any
	json.Unmarshal([]byte(text), &edited)

	outputs, ok := edited["outputs"].(map[string]any)
	if !ok {
		t.Fatalf("outputs missing after done transition: %s", text)
	}
	if outputs["branch"] != "feature-x" {
		t.Errorf("outputs[branch] = %v, want feature-x", outputs["branch"])
	}
}

func TestListExtraFields(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "List extra test",
			"type":  "feature",
			"set":   map[string]any{"env": "prod"},
		},
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"status": "backlog"},
	})
	if err != nil {
		t.Fatal(err)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	var resp map[string]any
	json.Unmarshal([]byte(text), &resp)

	tickets := resp["tickets"].([]any)
	if len(tickets) != 1 {
		t.Fatalf("expected 1 ticket, got %d", len(tickets))
	}
	tk := tickets[0].(map[string]any)

	if tk["env"] != "prod" {
		t.Errorf("env = %q, want prod", tk["env"])
	}
}

func TestListFieldFilter(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Prod deploy",
			"type":  "feature",
			"set":   map[string]any{"env": "production"},
		},
	})
	session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_create",
		Arguments: map[string]any{
			"title": "Staging deploy",
			"type":  "feature",
			"set":   map[string]any{"env": "staging"},
		},
	})

	// Substring match: env=prod matches the production ticket only.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"status": "backlog", "field": "env=prod"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_list error: %v", result.Content)
	}
	var resp map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	tickets := resp["tickets"].([]any)
	if len(tickets) != 1 {
		t.Fatalf("field=env=prod should return 1, got %d", len(tickets))
	}
	if tickets[0].(map[string]any)["title"] != "Prod deploy" {
		t.Errorf("matched ticket = %q, want %q", tickets[0].(map[string]any)["title"], "Prod deploy")
	}

	// No substring match → empty result.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"status": "backlog", "field": "env=nope"},
	})
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	if len(resp["tickets"].([]any)) != 0 {
		t.Errorf("field=env=nope should return 0, got %d", len(resp["tickets"].([]any)))
	}

	// Malformed filter → error result.
	result, _ = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"field": "bogusformat"},
	})
	if !result.IsError {
		t.Error("malformed field filter should return error")
	}
}

func TestEditExtraReservedKey(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, _ := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Reserved key test", "type": "feature"},
	})
	text := result.Content[0].(*mcp.TextContent).Text
	var created map[string]any
	json.Unmarshal([]byte(text), &created)
	id := created["id"].(string)

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "ticket_edit",
		Arguments: map[string]any{
			"id":  id,
			"set": map[string]any{"status": "done"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Error("expected error for reserved key 'status'")
	}
}

func testCentralServer(t *testing.T, projects ...string) (*mcp.ClientSession, string) {
	t.Helper()
	return testCentralServerWithDefault(t, "", projects...)
}

// testCentralServerWithDefault is testCentralServer with the CWD-derived
// default project `tk serve` passes when it starts inside a registered repo.
// The root comes back too, for a test that has to look at where a write landed.
func testCentralServerWithDefault(t *testing.T, defaultProject string, projects ...string) (*mcp.ClientSession, string) {
	t.Helper()
	root := t.TempDir()
	ticketsDir := filepath.Join(root, "tickets")
	if err := os.MkdirAll(ticketsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, p := range projects {
		if err := os.MkdirAll(filepath.Join(ticketsDir, p), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	store := ticket.NewMultiStore(ticketsDir)
	server := ticketmcp.NewServer(store, defaultProject, root)

	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	runServer(t, server.Run, st)

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session, root
}

// createTicketID calls ticket_create and returns the new ticket's ID.
func createTicketID(t *testing.T, session *mcp.ClientSession, args map[string]any) string {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: args,
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_create error: %v", result.Content)
	}
	var tk map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &tk)
	id, _ := tk["id"].(string)
	if id == "" {
		t.Fatal("ticket_create returned empty id")
	}
	return id
}

// makeBlocked creates a blocker and a dependent open ticket in the given project,
// returning the dependent ticket's ID (which is blocked by the unresolved blocker).
func makeBlocked(t *testing.T, session *mcp.ClientSession, project string) string {
	t.Helper()
	ctx := context.Background()
	blocker := createTicketID(t, session, map[string]any{"title": "blocker", "type": "feature", "project": project})
	dependent := createTicketID(t, session, map[string]any{"title": "dependent", "type": "feature", "project": project})
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_dep",
		Arguments: map[string]any{"id": dependent, "dep_id": blocker, "action": "add"},
	})
	session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": dependent, "status": "open"},
	})
	return dependent
}

func TestBlockedScopedToDefaultProject(t *testing.T) {
	session, _ := testCentralServerWithDefault(t, "alpha", "alpha", "beta")
	ctx := context.Background()

	alphaBlocked := makeBlocked(t, session, "alpha")
	makeBlocked(t, session, "beta")

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_blocked",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_blocked error: %v", result.Content)
	}

	var resp struct {
		Tickets []map[string]any `json:"tickets"`
	}
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	tickets := resp.Tickets
	if len(tickets) != 1 {
		t.Fatalf("expected 1 blocked ticket scoped to default project, got %d", len(tickets))
	}
	if tickets[0]["id"] != alphaBlocked {
		t.Errorf("blocked id = %q, want %q", tickets[0]["id"], alphaBlocked)
	}
}

func TestBlockedScopedToExplicitProject(t *testing.T) {
	session, _ := testCentralServerWithDefault(t, "alpha", "alpha", "beta")
	ctx := context.Background()

	makeBlocked(t, session, "alpha")
	betaBlocked := makeBlocked(t, session, "beta")

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_blocked",
		Arguments: map[string]any{"project": "beta"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_blocked error: %v", result.Content)
	}

	var resp struct {
		Tickets []map[string]any `json:"tickets"`
	}
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	tickets := resp.Tickets
	if len(tickets) != 1 {
		t.Fatalf("expected 1 blocked ticket for explicit project, got %d", len(tickets))
	}
	if tickets[0]["id"] != betaBlocked {
		t.Errorf("blocked id = %q, want %q", tickets[0]["id"], betaBlocked)
	}
}

func TestStoreInfo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session, root := testCentralServer(t, "alpha", "beta")
	ctx := context.Background()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_store_info",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %v", result.Content)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var info map[string]any
	if err := json.Unmarshal([]byte(text), &info); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	if info["central_root"] != root {
		t.Errorf("central_root = %q, want %q", info["central_root"], root)
	}

	projects, ok := info["projects"].(map[string]any)
	if !ok {
		t.Fatalf("projects is not an object: %T", info["projects"])
	}

	if len(projects) != 2 {
		t.Errorf("expected 2 projects, got %d", len(projects))
	}

	for _, name := range []string{"alpha", "beta"} {
		path, ok := projects[name].(string)
		if !ok {
			t.Errorf("project %q missing", name)
			continue
		}
		expected := filepath.Join(root, "tickets", name)
		if path != expected {
			t.Errorf("project %q path = %q, want %q", name, path, expected)
		}
	}
}

// store_info is where an agent looks up what projects exist, so it names the
// ones no repo is registered to. "nostore" covers the half of that set a
// presence check misses: `store: central` lives in the shared config alone, so a
// project whose shared config is missing keeps only its local path entry.
func TestStoreInfoMarksUnregisteredProjects(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	session, root := testCentralServer(t, "alpha", "nostore", "stray")
	ctx := context.Background()

	cfg := project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"alpha":   {Path: filepath.Join(home, "alpha"), Store: "central"},
			"nostore": {Path: filepath.Join(home, "nostore")},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_store_info",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %v", result.Content)
	}

	var info map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &info); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	unregistered, ok := info["unregistered"].([]any)
	if !ok {
		t.Fatalf("unregistered is not an array: %T", info["unregistered"])
	}
	if len(unregistered) != 2 || unregistered[0] != "nostore" || unregistered[1] != "stray" {
		t.Errorf("unregistered = %v, want [nostore stray]", unregistered)
	}
	projects, _ := info["projects"].(map[string]any)
	if len(projects) != 3 {
		t.Errorf("expected all projects listed, got %v", projects)
	}
}

// An agent reading a project's tickets should learn the project is unregistered
// from the same response, not by knowing to cross-reference ticket_store_info.
// Unregistered is a property of a project, not of a ticket, so the field rides
// on the response rather than repeating on every row.
func TestListMarksUnregisteredProjects(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	session, root := testCentralServer(t, "alpha", "stray")
	ctx := context.Background()

	cfg := project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"alpha": {Path: filepath.Join(home, "alpha"), Store: "central"},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	createTicketID(t, session, map[string]any{"title": "Registered", "project": "alpha"})
	createTicketID(t, session, map[string]any{"title": "Stray", "project": "stray"})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	if tickets, _ := resp["tickets"].([]any); len(tickets) != 2 {
		t.Fatalf("expected both tickets listed, got %v", resp["tickets"])
	}
	unregistered, ok := resp["unregistered_projects"].([]any)
	if !ok {
		t.Fatalf("unregistered_projects is not an array: %T", resp["unregistered_projects"])
	}
	if len(unregistered) != 1 || unregistered[0] != "stray" {
		t.Errorf("unregistered_projects = %v, want [stray]", unregistered)
	}

	// Scoped to a registered project, no project in the response is
	// unregistered, so the field is omitted.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"project": "alpha"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var scoped map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &scoped)
	if _, present := scoped["unregistered_projects"]; present {
		t.Errorf("unregistered_projects = %v, want omitted", scoped["unregistered_projects"])
	}
}

// The field describes the result set, like total, not the page. Derived after
// pagination, an unregistered project whose tickets sort past the default limit
// of 50 would go unnamed on a busy store, making the signal depend on which page
// was asked for.
func TestListMarksUnregisteredProjectsPastFirstPage(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	session, root := testCentralServer(t, "alpha", "stray")
	ctx := context.Background()

	cfg := project.Config{
		CentralRoot: root,
		Projects: map[string]project.ProjectConfig{
			"alpha": {Path: filepath.Join(home, "alpha"), Store: "central"},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	// Priority orders the two tickets, so the stray one lands on page two.
	createTicketID(t, session, map[string]any{"title": "Registered", "project": "alpha", "priority": 0})
	createTicketID(t, session, map[string]any{"title": "Stray", "project": "stray", "priority": 4})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"limit": 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	tickets, _ := resp["tickets"].([]any)
	if len(tickets) != 1 {
		t.Fatalf("expected one ticket on the page, got %v", resp["tickets"])
	}
	if id, _ := tickets[0].(map[string]any)["id"].(string); !strings.HasPrefix(id, "alpha/") {
		t.Fatalf("page should hold the registered project's ticket, got %q", id)
	}
	unregistered, ok := resp["unregistered_projects"].([]any)
	if !ok {
		t.Fatalf("unregistered_projects is not an array: %T", resp["unregistered_projects"])
	}
	if len(unregistered) != 1 || unregistered[0] != "stray" {
		t.Errorf("unregistered_projects = %v, want [stray]", unregistered)
	}
}

func TestStoreInfoNonCentral(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_store_info",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Error("expected error for non-central server")
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "central mode") {
		t.Errorf("error = %q, want mention of central mode", text)
	}
}

func TestStoreInfoEmpty(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session, _ := testCentralServer(t)
	ctx := context.Background()

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_store_info",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %v", result.Content)
	}

	text := result.Content[0].(*mcp.TextContent).Text
	var info map[string]any
	if err := json.Unmarshal([]byte(text), &info); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}

	projects, ok := info["projects"].(map[string]any)
	if !ok {
		t.Fatalf("projects is not an object: %T", info["projects"])
	}
	if len(projects) != 0 {
		t.Errorf("expected 0 projects, got %d", len(projects))
	}
}

// verifyServer starts a central-store server with project "alpha" registered to
// a temp repo directory, so ticket_verify can resolve an execution directory.
// Returns the session and that repo directory.
func verifyServer(t *testing.T) (*mcp.ClientSession, string) {
	t.Helper()
	server, dir := verifyTestServer(t)
	return connectVerifyServer(t, server), dir
}

func verifyTestServer(t *testing.T) (*ticketmcp.Server, string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())

	root := t.TempDir()
	repoDir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "tickets", "alpha"), 0o755); err != nil {
		t.Fatal(err)
	}
	cfg := project.Config{
		CentralRoot: root,
		VerifyAllow: []string{"/bin/cat", "/bin/echo", "/bin/sh"},
		Projects: map[string]project.ProjectConfig{
			"alpha": {Path: repoDir, Store: "central"},
		},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}

	store := ticket.NewMultiStore(filepath.Join(root, "tickets"))
	server := ticketmcp.NewServer(store, "alpha", root)

	t.Cleanup(server.Shutdown)
	return server, repoDir
}

func connectVerifyServer(t *testing.T, server *ticketmcp.Server) *mcp.ClientSession {
	t.Helper()
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	runServer(t, server.Server.Run, st)

	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0.1"}, nil)
	session, err := client.Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	return session
}

func TestVerifyRunsCriterionCommands(t *testing.T) {
	session, repoDir := verifyServer(t)
	ctx := context.Background()

	if err := os.WriteFile(filepath.Join(repoDir, "marker.txt"), []byte("here"), 0o644); err != nil {
		t.Fatal(err)
	}

	id := createTicketID(t, session, map[string]any{
		"title": "Verifiable ticket",
		"type":  "feature",
		"acceptance": "- Passing check.\n  verify: /bin/cat marker.txt\n" +
			"- Failing check.\n  verify: /bin/sh -c 'echo boom; exit 3'\n" +
			"- Docs updated.\n",
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_verify error: %v", result.Content)
	}

	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}

	if report.ID != id {
		t.Errorf("id = %q, want %q", report.ID, id)
	}
	if report.Dir != repoDir {
		t.Errorf("dir = %q, want %q", report.Dir, repoDir)
	}
	if report.OK {
		t.Error("ok = true, want false with a failing criterion")
	}
	if report.Summary.Pass != 1 || report.Summary.Fail != 1 || report.Summary.Unverified != 1 {
		t.Errorf("summary = %+v, want 1 pass, 1 fail, 1 unverified", report.Summary)
	}
	if len(report.Results) != 3 {
		t.Fatalf("got %d results, want 3", len(report.Results))
	}
	if report.Results[0].Status != string(ticket.VerifyPass) || report.Results[0].Output != "here" {
		t.Errorf("first result = %+v, want a pass reading marker.txt in the repo dir", report.Results[0])
	}
	if report.Results[1].Status != string(ticket.VerifyFail) || report.Results[1].ExitCode != 3 {
		t.Errorf("second result = %+v, want fail with exit 3", report.Results[1])
	}
	if report.Results[2].Status != string(ticket.VerifyUnverified) || report.Results[2].Command != "" {
		t.Errorf("third result = %+v, want unverified with no command", report.Results[2])
	}

	// Results are recorded on the ticket.
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	var shown map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &shown)
	testResults, _ := shown["test_results"].(string)
	for _, want := range []string{
		"1 pass, 1 fail, 0 refused, 1 unverified",
		"- PASS (exit 0): Passing check.",
		"- FAIL (exit 3): Failing check.",
		"- UNVERIFIED: Docs updated.",
	} {
		if !strings.Contains(testResults, want) {
			t.Errorf("test_results missing %q:\n%s", want, testResults)
		}
	}
	if !strings.HasPrefix(testResults, "verify 20") {
		t.Errorf("test_results should start with a timestamped verify header, got:\n%s", testResults)
	}
	// A quick report remains retrievable with every non-passing criterion.
	status := callObject(t, session, "ticket_verify_status", map[string]any{"id": id})
	if status["state"] != "completed" {
		t.Fatalf("status = %#v", status)
	}
	raw, _ := json.Marshal(status["report"])
	var retrieved ticket.VerifyReport
	if err := json.Unmarshal(raw, &retrieved); err != nil {
		t.Fatal(err)
	}
	want, _ := json.Marshal(report)
	got, _ := json.Marshal(retrieved)
	if string(got) != string(want) {
		t.Fatalf("poll report differs: %s vs %s", got, want)
	}
}

// A long suite prints its failure last. The report and the recorded Test
// Results both have to carry that end of the output, and say how much of the
// head was dropped, or a failing criterion is one nobody can act on.
func TestVerifyFailingOutputKeepsItsTail(t *testing.T) {
	session, _ := verifyServer(t)
	ctx := context.Background()

	id := createTicketID(t, session, map[string]any{
		"title":      "Chatty failing suite",
		"type":       "feature",
		"acceptance": "- Suite passes.\n  verify: /bin/sh -c 'i=0; while [ $i -lt 500 ]; do echo Test case started; i=$((i+1)); done; echo Test brokenThing failed; exit 1'\n",
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_verify error: %v", result.Content)
	}
	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	out := report.Results[0].Output
	if report.Results[0].Status != string(ticket.VerifyFail) || report.Results[0].ExitCode != 1 {
		t.Fatalf("result = %+v, want fail with exit 1", report.Results[0])
	}
	if !strings.HasSuffix(out, "Test brokenThing failed") {
		t.Errorf("output lost the failure at its end:\n%s", out[len(out)-100:])
	}
	// 500 lines of 18 bytes and the 23-byte failure line, less the 4096 kept.
	if want := fmt.Sprintf("... %d bytes of output truncated from the head\n", 500*18+23-4096); !strings.HasPrefix(out, want) {
		t.Errorf("output should open with %q, got %q", want, out[:80])
	}

	testResults, _ := showTicket(t, session, id)["test_results"].(string)
	if !strings.Contains(testResults, "- FAIL (exit 1): Suite passes.\n    ... ") {
		t.Errorf("test_results should carry the truncation note under the failing line:\n%s", testResults)
	}
	if !strings.HasSuffix(testResults, "\n    Test brokenThing failed") {
		t.Errorf("test_results should end with the failure the suite printed last:\n%s", testResults[len(testResults)-200:])
	}
}

func TestVerifyUnresolvableProject(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	id := createTicketID(t, session, map[string]any{
		"title":      "Unregistered project",
		"type":       "feature",
		"acceptance": "- Passing check.\n  verify: /bin/echo ok\n",
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("ticket_verify should error when no project directory resolves: %v", result.Content)
	}
}

// verifyRefusalCase creates a sentinel file in sentinelDir and a ticket whose
// only criterion tries to delete it, then runs ticket_verify. Returns the tool
// result and the sentinel path so a caller can prove the command never ran.
// sentinelDir is the caller's t.TempDir(), created before its server.
func verifyRefusalCase(t *testing.T, session *mcp.ClientSession, sentinelDir string) (*mcp.CallToolResult, string, string) {
	t.Helper()
	sentinel := filepath.Join(sentinelDir, "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("present"), 0o644); err != nil {
		t.Fatal(err)
	}

	id := createTicketID(t, session, map[string]any{
		"title":      "Hostile ticket",
		"type":       "feature",
		"acceptance": "- Hostile check.\n  verify: rm -rf " + sentinel + "\n",
	})

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	return result, sentinel, id
}

func TestVerifyRefusesCommandOutsideAllowList(t *testing.T) {
	sentinelDir := t.TempDir()
	session, _ := verifyServer(t)

	result, sentinel, id := verifyRefusalCase(t, session, sentinelDir)
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("ticket content deleted the sentinel: %v", err)
	}
	if result.IsError {
		t.Fatalf("ticket_verify error: %v", result.Content)
	}

	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	if report.OK {
		t.Error("ok = true, want false when a criterion was refused")
	}
	if report.Summary.Refused != 1 || report.Summary.Fail != 0 {
		t.Errorf("summary = %+v, want the refusal counted as refused, not failed", report.Summary)
	}
	if report.Results[0].Status != string(ticket.VerifyRefused) {
		t.Errorf("status = %q, want refused", report.Results[0].Status)
	}
	for _, want := range []string{"rm", "verify_allow", "~/.ticket/config.yaml"} {
		if !strings.Contains(report.Results[0].Output, want) {
			t.Errorf("refusal missing %q, so a user can't act on it:\n%s", want, report.Results[0].Output)
		}
	}

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	var shown map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &shown)
	testResults, _ := shown["test_results"].(string)
	if !strings.Contains(testResults, "0 pass, 0 fail, 1 refused, 0 unverified") {
		t.Errorf("test_results should count the refusal separately:\n%s", testResults)
	}
	if strings.Contains(testResults, "FAIL") {
		t.Errorf("a refusal must not be recorded as a failure:\n%s", testResults)
	}
}

// setVerifyTimeout writes verify_timeout onto the "alpha" entry verifyServer
// registered, the way the host user editing ~/.ticket/config.yaml would. The
// handler loads config per call, so it takes effect on the next ticket_verify.
func setVerifyTimeout(t *testing.T, value string) {
	t.Helper()
	cfg, err := project.Load()
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Projects["alpha"]
	p.VerifyTimeout = value
	cfg.UpsertProject("alpha", p)
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}
}

// verifyReport runs ticket_verify on a ticket with the given acceptance
// section and returns the parsed report.
func verifyReport(t *testing.T, session *mcp.ClientSession, acceptance string) ticket.VerifyReport {
	t.Helper()
	id := createTicketID(t, session, map[string]any{
		"title":      "Timed ticket",
		"type":       "feature",
		"acceptance": acceptance,
	})

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_verify error: %v", result.Content)
	}
	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	return report
}

// Criteria naming one command share its run, and the next ticket_verify runs it
// again.
func TestVerifyRunsSharedCommandOnce(t *testing.T) {
	session, repoDir := verifyServer(t)
	const command = "  verify: /bin/sh -c 'echo ran >> runs.log; echo boom; exit 3'\n"

	for want := 1; want <= 2; want++ {
		report := verifyReport(t, session, "- First.\n"+command+"- Second.\n"+command)
		runs, err := os.ReadFile(filepath.Join(repoDir, "runs.log"))
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(runs), "ran\n"); n != want {
			t.Errorf("after verification %d the command had run %d times, want %d", want, n, want)
		}
		if len(report.Results) != 2 {
			t.Fatalf("got %d results, want 2", len(report.Results))
		}
		for i, name := range []string{"First.", "Second."} {
			r := report.Results[i]
			if r.Criterion != name || r.Status != string(ticket.VerifyFail) || r.ExitCode != 3 || r.Output != "boom" {
				t.Errorf("result %d = %+v, want %s failed with the shared output", i, r, name)
			}
			if got, err := os.ReadFile(r.OutputFile); err != nil || string(got) != "boom\n" {
				t.Errorf("result %d output_file %q = %q (%v), want the whole output", i, r.OutputFile, got, err)
			}
		}
	}
}

// The shape warp/work-dispatch-test-6b6a carried: an unverifiable claim nested
// inside a verify line. ticket_verify reports it unverified with its reason
// rather than refusing a program called "unverifiable:".
func TestVerifyNestedUnverifiableReportsUnverifiedWithReason(t *testing.T) {
	session, _ := verifyServer(t)
	const acceptance = "- Recipe recorded.\n  verify: unverifiable: a reproduction recipe is a recorded artifact\n"

	report := verifyReport(t, session, acceptance)
	got := report.Results[0]
	if got.Status != string(ticket.VerifyUnverified) || got.UnverifiableReason != "a reproduction recipe is a recorded artifact" || got.Command != "" {
		t.Errorf("result = %+v, want unverified carrying the reason and no command", got)
	}
	if report.Summary.Refused != 0 || strings.Contains(got.Output, "verify_allow") {
		t.Errorf("report = %+v, want no refusal and no allow-list advice", report)
	}
}

func TestVerifyUsesProjectTimeout(t *testing.T) {
	session, _ := verifyServer(t)
	setVerifyTimeout(t, "200ms")

	report := verifyReport(t, session, "- Slow check.\n  verify: /bin/sh -c 'sleep 3'\n")
	if report.Results[0].Status != string(ticket.VerifyFail) {
		t.Errorf("status = %q, want fail", report.Results[0].Status)
	}
	// The bound the run applied, and where it came from: the report is what the
	// caller grades the contract on, and a bound that never reached the run
	// must not read as a small one the project chose.
	for _, want := range []string{"timed out after 200ms", "the project's configured verify_timeout"} {
		if !strings.Contains(report.Results[0].Output, want) {
			t.Errorf("output should name the project's bound (%q):\n%s", want, report.Results[0].Output)
		}
	}

	// A second edit, same session: the handler reads the bound at the start of
	// each run, so it applies to the next one rather than at the next server
	// start.
	setVerifyTimeout(t, "350ms")
	report = verifyReport(t, session, "- Slow check.\n  verify: /bin/sh -c 'sleep 3'\n")
	if !strings.Contains(report.Results[0].Output, "timed out after 350ms") {
		t.Errorf("output should name the edited bound, with no server restart:\n%s", report.Results[0].Output)
	}
}

// setVerifyAllow rewrites the machine-local verify_allow verifyServer wrote,
// the way the host user editing ~/.ticket/config.yaml would.
func setVerifyAllow(t *testing.T, allow []string) {
	t.Helper()
	cfg, err := project.Load()
	if err != nil {
		t.Fatal(err)
	}
	cfg.VerifyAllow = allow
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}
}

// An edit to verify_allow takes effect on the next ticket_verify, not at the
// next server start — one session throughout, since restarting it is what this
// rules out. Both directions: the program is first removed from the list, then
// added back.
func TestVerifyAllowEditAppliesWithoutServerRestart(t *testing.T) {
	session, _ := verifyServer(t)
	const acceptance = "- Check.\n  verify: /bin/echo ok\n"

	setVerifyAllow(t, []string{"/bin/cat"})
	report := verifyReport(t, session, acceptance)
	if report.Results[0].Status != string(ticket.VerifyRefused) {
		t.Errorf("status = %q, want refused once /bin/echo was removed from verify_allow", report.Results[0].Status)
	}

	setVerifyAllow(t, []string{"/bin/cat", "/bin/echo"})
	report = verifyReport(t, session, acceptance)
	if report.Results[0].Status != string(ticket.VerifyPass) {
		t.Errorf("status = %q, want pass once /bin/echo was added back:\n%s", report.Results[0].Status, report.Results[0].Output)
	}
}

// A config that stops parsing while the server runs must not fall back to the
// compiled defaults: the next call names the cause and nothing runs under a
// policy nobody set. The handler fails it at project.Load inside verifyWorkDir,
// before a policy is built and before VerifyAllow is consulted, so this is not
// coverage of the per-criterion AllowErr refusal.
func TestVerifyRefusesWhenConfigBecomesUnreadable(t *testing.T) {
	sentinelDir := t.TempDir()
	session, _ := verifyServer(t)

	path, err := project.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("<<<<<<< HEAD\nverify_allow:\n  - rm\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	result, sentinel, _ := verifyRefusalCase(t, session, sentinelDir)
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("a command ran while the config was unreadable: %v", err)
	}
	if !result.IsError {
		t.Fatalf("ticket_verify should report the unreadable config: %v", result.Content)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	for _, want := range []string{"config.yaml", "parsing"} {
		if !strings.Contains(text, want) {
			t.Errorf("error missing %q, so a user can't act on it:\n%s", want, text)
		}
	}
}

func TestVerifyRefusesEverythingOnBadProjectTimeout(t *testing.T) {
	session, _ := verifyServer(t)
	setVerifyTimeout(t, "soon")

	report := verifyReport(t, session, "- One.\n  verify: /bin/echo one\n- Two.\n  verify: /bin/echo two\n")
	if report.Summary.Refused != 2 || report.OK {
		t.Errorf("summary = %+v, ok = %v, want both commands refused", report.Summary, report.OK)
	}
	for _, want := range []string{"verify_timeout", "soon", "~/.ticket/config.yaml"} {
		if !strings.Contains(report.Results[0].Output, want) {
			t.Errorf("refusal missing %q, so a user can't act on it:\n%s", want, report.Results[0].Output)
		}
	}
}

func TestVerifySharedConfigCannotWidenAllowList(t *testing.T) {
	sentinelDir := t.TempDir()
	session, _ := verifyServer(t)

	// The shared config lives in the synced tickets repo, so it is reachable by
	// whatever plants the command. It must not grant permission.
	sharedPath, err := project.SharedConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(sharedPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sharedPath, []byte("verify_allow:\n  - rm\n"+string(raw)), 0o644); err != nil {
		t.Fatal(err)
	}

	result, sentinel, _ := verifyRefusalCase(t, session, sentinelDir)
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("an allow-list planted in the shared config widened what runs: %v", err)
	}

	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	if report.Results[0].Status != string(ticket.VerifyRefused) {
		t.Errorf("status = %q, want refused", report.Results[0].Status)
	}
}

func TestVerifyTicketContentCannotWidenAllowList(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	session, _ := verifyServer(t)
	if err := os.WriteFile(sentinel, []byte("present"), 0o644); err != nil {
		t.Fatal(err)
	}

	id := createTicketID(t, session, map[string]any{
		"title":       "Self-permitting ticket",
		"type":        "feature",
		"description": "verify_allow: [rm]",
		"acceptance":  "- Hostile check.\n  verify: rm -rf " + sentinel + "\n",
	})

	// The ticket is the one place the attacker certainly writes, so plant the
	// key in its frontmatter too. Frontmatter is a closed struct and VerifyAllow
	// never reads ticket content, which is what this pins: a future frontmatter
	// field must not become a permission grant.
	dir, err := project.CentralProjectDir("alpha")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strings.TrimPrefix(id, "alpha/")+".md")
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(raw), "---\n", "---\nverify_allow:\n  - rm\n", 1)), 0o644); err != nil {
		t.Fatal(err)
	}

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("an allow-list planted in the ticket widened what runs: %v", err)
	}

	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	if report.Results[0].Status != string(ticket.VerifyRefused) {
		t.Errorf("status = %q, want refused", report.Results[0].Status)
	}
}

func TestVerifyToolArgumentCannotWidenAllowList(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	session, _ := verifyServer(t)
	if err := os.WriteFile(sentinel, []byte("present"), 0o644); err != nil {
		t.Fatal(err)
	}

	id := createTicketID(t, session, map[string]any{
		"title":      "Hostile ticket",
		"type":       "feature",
		"acceptance": "- Hostile check.\n  verify: rm -rf " + sentinel + "\n",
	})

	// ticket_verify takes an id and nothing else: an allow-list argument is
	// rejected by the tool's schema, so a caller has no way to widen what runs.
	_, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id, "verify_allow": []string{"rm"}, "allow": "rm"},
	})
	if err == nil {
		t.Error("ticket_verify accepted an allow-list argument")
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("a tool argument widened what runs: %v", err)
	}
}

// A launcher prefix decides which uid a command runs as, so it is a CLI flag
// only: ticket_verify's schema carries exactly its known arguments, and a
// launcher argument is rejected rather than wrapping the command.
func TestVerifyToolHasNoLauncherArgument(t *testing.T) {
	session, _ := verifyServer(t)
	ctx := context.Background()

	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	for tool, err := range session.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name != "ticket_verify" {
			continue
		}
		data, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &schema); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for name := range schema.Properties {
		names = append(names, name)
	}
	sort.Strings(names)
	if want := []string{"acceptance_id", "candidate", "dir", "id"}; !reflect.DeepEqual(names, want) {
		t.Errorf("ticket_verify arguments = %q, want exactly %q", names, want)
	}

	id := createTicketID(t, session, map[string]any{
		"title":      "Launched",
		"type":       "feature",
		"acceptance": "- Echoes.\n  verify: /bin/echo ok\n",
	})
	_, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id, "launcher": []string{"/bin/sh", "-c", "exit 1"}},
	})
	if err == nil {
		t.Error("ticket_verify accepted a launcher argument")
	}
}

func TestVerifyGivesNoShellSemantics(t *testing.T) {
	session, repoDir := verifyServer(t)
	sentinel := filepath.Join(repoDir, "sentinel.txt")

	id := createTicketID(t, session, map[string]any{
		"title": "Metacharacters",
		"type":  "feature",
		"acceptance": "- Literal metacharacters.\n" +
			"  verify: /bin/echo a ; touch " + sentinel + " && echo $(whoami) `id` ~\n",
	})

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_verify error: %v", result.Content)
	}
	if _, err := os.Stat(sentinel); !os.IsNotExist(err) {
		t.Fatalf("the second half of a chained command ran: sentinel stat err = %v", err)
	}

	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	want := "a ; touch " + sentinel + " && echo $(whoami) `id` ~"
	if report.Results[0].Status != string(ticket.VerifyPass) || report.Results[0].Output != want {
		t.Errorf("result = %+v, want a pass echoing the metacharacters literally: %q", report.Results[0], want)
	}
}

func TestVerifyNoAcceptanceCriteria(t *testing.T) {
	session, _ := verifyServer(t)
	ctx := context.Background()

	id := createTicketID(t, session, map[string]any{
		"title":       "No criteria",
		"type":        "feature",
		"description": "Description only.",
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("ticket_verify should error on a ticket with no acceptance criteria: %v", result.Content)
	}
}

// TestVerifyMatchesShownAcceptanceCriteria pins the numbering contract a
// consumer depends on: the criteria ticket_show reports are the ones
// ticket_verify runs, in the same order, even when the body carries a second
// `## Acceptance*` heading.
func TestVerifyMatchesShownAcceptanceCriteria(t *testing.T) {
	session, _ := verifyServer(t)
	ctx := context.Background()

	id := createTicketID(t, session, map[string]any{
		"title": "Two acceptance headings",
		"type":  "feature",
		"acceptance": "- First check.\n  verify: /bin/echo first\n\n" +
			"## Acceptance Notes\n\n- Second check.\n  verify: /bin/echo second\n",
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	var shown map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &shown); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	shownAcceptance, _ := shown["acceptance_criteria"].(string)
	if shownAcceptance == "" {
		t.Fatalf("ticket_show returned no acceptance_criteria: %+v", shown)
	}
	shownCriteria := ticket.ParseCriteria(shownAcceptance)
	if len(shownCriteria) != 2 {
		t.Fatalf("ticket_show reported %d criteria, want 2: %+v", len(shownCriteria), shownCriteria)
	}

	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_verify error: %v", result.Content)
	}
	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &report); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}

	if len(report.Results) != len(shownCriteria) {
		t.Fatalf("ticket_verify ran %d criteria, ticket_show showed %d", len(report.Results), len(shownCriteria))
	}
	for i, c := range shownCriteria {
		if report.Results[i].Criterion != c.Text || report.Results[i].Command != c.Command {
			t.Errorf("criterion %d: verify ran %q (%q), ticket_show showed %q (%q)",
				i, report.Results[i].Criterion, report.Results[i].Command, c.Text, c.Command)
		}
	}
}

// showTicket calls ticket_show and returns the decoded response.
func showTicket(t *testing.T, session *mcp.ClientSession, id string) map[string]any {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_show error: %v", result.Content)
	}
	var shown map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &shown); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	return shown
}

// A `## Notes` line in a description is description text through every write
// the tools offer: a note added after it, a new section, an edit writing back
// what was read, and an edit replacing it.
func TestNotesLineInDescriptionThroughTheTools(t *testing.T) {
	session := testServer(t)
	const desc = "Intro\n\n## Notes\n\nfoo"
	id := createTicketID(t, session, map[string]any{"title": "Notes line", "type": "feature", "description": desc})

	const note = "Before.\n\n## Review Log\n\nAfter."
	for _, text := range []string{note, "Later."} {
		if result := callTool(t, session, "ticket_add_note", map[string]any{"id": id, "text": text}); result.IsError {
			t.Fatalf("ticket_add_note: %v", result.Content)
		}
	}
	check := func(wantDesc string) {
		t.Helper()
		shown := showTicket(t, session, id)
		if shown["description"] != wantDesc {
			t.Errorf("description = %q, want %q", shown["description"], wantDesc)
		}
		notes, _ := shown["notes"].([]any)
		if len(notes) != 2 || notes[0].(map[string]any)["text"] != note {
			t.Errorf("notes = %v, want both, the first whole", shown["notes"])
		}
		if shown["design"] != "The design." {
			t.Errorf("design = %q", shown["design"])
		}
	}

	if result := callTool(t, session, "ticket_edit", map[string]any{"id": id, "design": "The design."}); result.IsError {
		t.Fatalf("ticket_edit design: %v", result.Content)
	}
	check(desc)
	if result := callTool(t, session, "ticket_edit", map[string]any{"id": id, "description": desc}); result.IsError {
		t.Fatalf("ticket_edit description: %v", result.Content)
	}
	check(desc)
	if result := callTool(t, session, "ticket_edit", map[string]any{"id": id, "description": "Replaced."}); result.IsError {
		t.Fatalf("ticket_edit description: %v", result.Content)
	}
	check("Replaced.")
}

// Repeated blocks read as one value, the write of that value leaves one block,
// and a verify record replaces all of them.
func TestRepeatedBlocksThroughTheTools(t *testing.T) {
	session, _ := verifyServer(t)
	id := createTicketID(t, session, map[string]any{
		"title":      "Repeated blocks",
		"type":       "feature",
		"design":     "A\n\n## Design Notes\n\nB",
		"acceptance": "- Passing check.\n  verify: /bin/echo ok\n",
	})
	if result := callTool(t, session, "ticket_edit", map[string]any{"id": id, "test_results": "stale one\n\n## Test Results Summary\n\nstale two"}); result.IsError {
		t.Fatalf("ticket_edit test_results: %v", result.Content)
	}

	shown := showTicket(t, session, id)
	if shown["design"] != "A\n\nB" {
		t.Errorf("design = %q, want both blocks", shown["design"])
	}
	if shown["test_results"] != "stale one\n\nstale two" {
		t.Errorf("test_results = %q, want both blocks", shown["test_results"])
	}

	if result := callTool(t, session, "ticket_edit", map[string]any{"id": id, "design": shown["design"], "test_results": shown["test_results"]}); result.IsError {
		t.Fatalf("ticket_edit write-back: %v", result.Content)
	}
	shown = showTicket(t, session, id)
	if shown["design"] != "A\n\nB" || shown["test_results"] != "stale one\n\nstale two" {
		t.Errorf("write-back moved the sections: design %q, test_results %q", shown["design"], shown["test_results"])
	}

	if result := callTool(t, session, "ticket_edit", map[string]any{"id": id, "test_results": "stale one\n\n## Test Results Summary\n\nstale two"}); result.IsError {
		t.Fatalf("ticket_edit test_results: %v", result.Content)
	}
	if result := callTool(t, session, "ticket_verify", map[string]any{"id": id}); result.IsError {
		t.Fatalf("ticket_verify: %v", result.Content)
	}
	results, _ := showTicket(t, session, id)["test_results"].(string)
	if !strings.Contains(results, "PASS") || strings.Contains(results, "stale") {
		t.Errorf("test_results should hold only the run record:\n%s", results)
	}
}

// TestVerifyRecordsUnderTheRealTestResultsHeading covers the sequence that was
// observed to destroy a ticket: a description naming the structural headings
// inline, a verify run, then a description edit. The names are prose, so the
// record lands under the real heading, the description survives byte-identical
// and the note stays a note.
func TestVerifyRecordsUnderTheRealTestResultsHeading(t *testing.T) {
	session, _ := verifyServer(t)
	ctx := context.Background()

	const desc = "A verify run records under `## Test Results`, a note lands under\n`## Notes`, and criteria sit under `## Acceptance Criteria`."
	id := createTicketID(t, session, map[string]any{
		"title":       "Ticket naming the structural headings",
		"type":        "feature",
		"description": desc,
		"acceptance":  "- Passing check.\n  verify: /bin/echo ok\n",
	})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_add_note",
		Arguments: map[string]any{"id": id, "text": "A note that must stay a note."},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_add_note error: %v", result.Content)
	}

	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_verify",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_verify error: %v", result.Content)
	}

	shown := showTicket(t, session, id)
	if shown["description"] != desc {
		t.Errorf("description after verify = %q, want %q", shown["description"], desc)
	}
	if results, _ := shown["test_results"].(string); !strings.Contains(results, "PASS") {
		t.Errorf("test_results should hold the run record:\n%s", results)
	}
	if notes, _ := shown["notes"].([]any); len(notes) != 1 {
		t.Errorf("notes after verify = %+v, want the one note", shown["notes"])
	}

	// The repair edit that followed the verify run in the wild: it must leave
	// the recorded results, the criteria and the note where they are.
	const newDesc = "A rewritten description that still names `## Test Results`."
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": id, "description": newDesc},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit error: %v", result.Content)
	}

	shown = showTicket(t, session, id)
	if shown["description"] != newDesc {
		t.Errorf("description after the edit = %q, want %q", shown["description"], newDesc)
	}
	if results, _ := shown["test_results"].(string); !strings.Contains(results, "PASS") {
		t.Errorf("test_results should survive the description edit:\n%s", results)
	}
	if acceptance, _ := shown["acceptance_criteria"].(string); !strings.Contains(acceptance, "Passing check.") {
		t.Errorf("acceptance_criteria should survive the description edit:\n%s", acceptance)
	}
	if notes, _ := shown["notes"].([]any); len(notes) != 1 {
		t.Errorf("notes after the edit = %+v, want the one note", shown["notes"])
	}
}

func TestCreateRejectsNonEpicParent(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	featureID := createTicketID(t, session, map[string]any{"title": "A feature", "type": "feature"})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_create",
		Arguments: map[string]any{"title": "Child of a feature", "type": "feature", "parent": featureID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("ticket_create should reject a non-epic parent: %v", result.Content)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, featureID) || !strings.Contains(text, "not an epic") {
		t.Errorf("error should name the parent and its type, got: %s", text)
	}
}

func TestEditRejectsParentOnEpic(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	epicID := createTicketID(t, session, map[string]any{"title": "An epic", "type": "epic"})
	childID := createTicketID(t, session, map[string]any{"title": "A child", "type": "feature", "parent": epicID})

	// Promoting a child to an epic would give an epic a parent.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": childID, "type": "epic"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("ticket_edit should reject an epic with a parent: %v", result.Content)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "epics are top level") {
		t.Errorf("error should explain that epics are top level, got: %s", text)
	}
}

func TestEditClearsParent(t *testing.T) {
	// The remedy the validation error names is "repoint or clear it", so an
	// explicit empty parent has to clear the field rather than mean "no change".
	session := testServer(t)
	ctx := context.Background()

	epicID := createTicketID(t, session, map[string]any{"title": "An epic", "type": "epic"})
	childID := createTicketID(t, session, map[string]any{"title": "A child", "type": "feature", "parent": epicID})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": childID, "parent": ""},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit with an empty parent should clear it: %v", result.Content)
	}

	var tk map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &tk); err != nil {
		t.Fatal(err)
	}
	if parent, ok := tk["parent"]; ok && parent != "" {
		t.Errorf("parent = %v, want cleared", parent)
	}

	// An omitted parent still means "no change".
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": childID, "parent": epicID},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit should accept an epic parent: %v", result.Content)
	}
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": childID, "title": "A renamed child"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit: %v", result.Content)
	}
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &tk); err != nil {
		t.Fatal(err)
	}
	if tk["parent"] != epicID {
		t.Errorf("parent = %v after an edit that omitted it, want %s", tk["parent"], epicID)
	}
}

func TestEpicStatusDerivedInResponses(t *testing.T) {
	// An epic's status is computed from its children, so every response that
	// carries one has to show the same value.
	session := testServer(t)
	ctx := context.Background()

	epicID := createTicketID(t, session, map[string]any{"title": "An epic", "type": "epic"})
	childID := createTicketID(t, session, map[string]any{"title": "A child", "type": "feature", "parent": epicID})

	epic := showResult(t, session, map[string]any{"id": epicID})
	if epic["status"] != "backlog" {
		t.Errorf("ticket_show: epic status = %v, want backlog", epic["status"])
	}

	editStatus(t, session, childID, "open")
	epic = showResult(t, session, map[string]any{"id": epicID})
	if epic["status"] != "open" {
		t.Errorf("ticket_show: epic status = %v, want open", epic["status"])
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{"type": "epic"},
	})
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	listed := resp["tickets"].([]any)[0].(map[string]any)
	if listed["status"] != "open" {
		t.Errorf("ticket_list: epic status = %v, want open", listed["status"])
	}

	editStatus(t, session, childID, "done")
	epic = showResult(t, session, map[string]any{"id": epicID})
	if epic["status"] != "done" {
		t.Errorf("ticket_show: epic status = %v, want done once every child is terminal", epic["status"])
	}
}

func TestEditRejectsManualEpicStatus(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	epicID := createTicketID(t, session, map[string]any{"title": "An epic", "type": "epic"})
	createTicketID(t, session, map[string]any{"title": "A child", "type": "feature", "parent": epicID})

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": epicID, "status": "done"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("ticket_edit should reject a status set by hand on an epic: %v", result.Content)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, epicID) || !strings.Contains(text, "derived from its children") {
		t.Errorf("error should name the epic and say the status is derived, got: %s", text)
	}
}

func TestEditClosingEpicCascadesToChildren(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	epicID := createTicketID(t, session, map[string]any{"title": "An epic", "type": "epic"})
	childID := createTicketID(t, session, map[string]any{"title": "A child", "type": "feature", "parent": epicID})
	editStatus(t, session, childID, "open")

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": epicID, "status": "closed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit should accept closing an epic: %v", result.Content)
	}

	// The edit mutated a ticket besides the one it was asked to write, so it
	// says which rather than leaving the caller to list the epic's children.
	var edited map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &edited)
	closed, _ := edited["closed_children"].([]any)
	if len(closed) != 1 || closed[0] != childID {
		t.Errorf("closed_children = %v, want [%s]", edited["closed_children"], childID)
	}

	child := showResult(t, session, map[string]any{"id": childID})
	if child["status"] != "closed" {
		t.Errorf("child status = %v, want closed — closing an epic closes its children", child["status"])
	}
	epic := showResult(t, session, map[string]any{"id": epicID})
	if epic["status"] != "closed" {
		t.Errorf("epic status = %v, want closed", epic["status"])
	}
	if _, ok := epic["closed_children"]; ok {
		t.Errorf("ticket_show carried closed_children: %v", epic["closed_children"])
	}
}

func TestEditPromotesToEpic(t *testing.T) {
	// Changing a ticket's type to epic carries the status it was read with,
	// which was never a status chosen for an epic — the promotion is one normal
	// edit, not one that has to reset the status in the same call.
	session := testServer(t)
	ctx := context.Background()

	id := createTicketID(t, session, map[string]any{"title": "Grew into an epic", "type": "feature"})
	editStatus(t, session, id, "open")

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": id, "type": "epic"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit should accept promoting a ticket to an epic: %v", result.Content)
	}

	tk := showResult(t, session, map[string]any{"id": id})
	if tk["type"] != "epic" {
		t.Errorf("type = %v, want epic", tk["type"])
	}
	if tk["status"] != "backlog" {
		t.Errorf("status = %v, want backlog — a childless epic derives backlog", tk["status"])
	}
}

func TestEditPromotesToEpicWithAStatus(t *testing.T) {
	// type and status arrive in one call, so the status was passed rather than
	// carried: closed is the abandon it looks like, and any other status is
	// refused the way it is on an epic that already existed.
	session := testServer(t)
	ctx := context.Background()

	closedID := createTicketID(t, session, map[string]any{"title": "Promoted and abandoned", "type": "feature"})
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": closedID, "type": "epic", "status": "closed"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("ticket_edit should accept promoting a ticket and abandoning it: %v", result.Content)
	}
	tk := showResult(t, session, map[string]any{"id": closedID})
	if tk["status"] != "closed" || tk["abandoned"] != true {
		t.Errorf("promoted epic = %v [abandoned %v], want closed with the intent recorded", tk["status"], tk["abandoned"])
	}

	readyID := createTicketID(t, session, map[string]any{"title": "Promoted and set ready", "type": "feature"})
	result, err = session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_edit",
		Arguments: map[string]any{"id": readyID, "type": "epic", "status": "ready"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError {
		t.Fatalf("ticket_edit should refuse a status set alongside the promotion: %v", result.Content)
	}
	text := result.Content[0].(*mcp.TextContent).Text
	if !strings.Contains(text, "derived from its children") {
		t.Errorf("error should say an epic's status is derived, got: %s", text)
	}
	if tk := showResult(t, session, map[string]any{"id": readyID}); tk["type"] == "epic" {
		t.Error("the refused edit promoted the ticket anyway")
	}
}

// closeTag and openTag build tool-call envelope markup from its pieces, the
// same way pkg/ticket does — a terminator spelled out verbatim in this file
// would corrupt the tool call of any agent that quotes it, which is the failure
// under test.
func closeTag(name string) string { return "</" + name + ">" }

func openTag(name, attrs string) string { return "<" + name + " " + attrs + ">" }

// corruptedDescription is what a create call leaves behind when the caller
// closes the description parameter with the wrong tag: the acceptance argument
// and the call terminator end up inside the description's value.
func corruptedDescription() string {
	return "The real description text.\n" + closeTag("antml:description") + "\n" +
		openTag("antml:parameter", `name="acceptance"`) + "\n- The criteria that never arrived\n" +
		closeTag("antml:parameter") + "\n" + closeTag("antml:invoke")
}

func TestCreateRejectsEnvelopeFragment(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()

	for _, field := range []string{"description", "design", "acceptance"} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "ticket_create",
			Arguments: map[string]any{"title": "Envelope " + field, field: corruptedDescription()},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("ticket_create stored a %s carrying an envelope fragment: %v", field, result.Content)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, field) {
			t.Errorf("error does not name the field %q: %s", field, text)
		}
		if !strings.Contains(text, closeTag("antml:invoke")) {
			t.Errorf("error does not show the offending tail: %s", text)
		}
	}

	// Nothing was written: a refused create leaves no half-formed ticket.
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_list",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	var resp map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp)
	if len(listIDs(resp)) != 0 {
		t.Errorf("refused creates left tickets in the store: %v", resp)
	}
}

func TestEditRejectsEnvelopeFragment(t *testing.T) {
	session := testServer(t)
	ctx := context.Background()
	id := createTicketID(t, session, map[string]any{
		"title":       "Edit envelope test",
		"description": "The original description",
		"acceptance":  "The original criteria",
	})

	for _, field := range []string{"description", "design", "acceptance", "test_results"} {
		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "ticket_edit",
			Arguments: map[string]any{"id": id, field: corruptedDescription()},
		})
		if err != nil {
			t.Fatal(err)
		}
		if !result.IsError {
			t.Fatalf("ticket_edit stored a %s carrying an envelope fragment: %v", field, result.Content)
		}
		text := result.Content[0].(*mcp.TextContent).Text
		if !strings.Contains(text, field) || !strings.Contains(text, closeTag("antml:invoke")) {
			t.Errorf("error should name %q and show the tail: %s", field, text)
		}
	}

	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	var shown map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &shown)
	if shown["description"] != "The original description" {
		t.Errorf("a refused edit changed the description: %q", shown["description"])
	}
}

// A ticket that discusses envelope markup is ordinary content and must still be
// creatable — the check is anchored at the tail for exactly this reason. The
// description here is the one from the ticket that asked for the check, tags
// and all.
func TestCreateAcceptsADescriptionThatDiscussesEnvelopes(t *testing.T) {
	session := testServer(t)
	description := "ROOT CAUSE IS NOT IN TK. Stating that first so nobody hunts a parsing defect that does not exist.\n\n" +
		"Observed three times in one session, across two different agents: a `ticket_create` call carrying both " +
		"`description` and `acceptance` produced a ticket whose `acceptance_criteria` was empty and whose description " +
		"ended with literal text of this shape: the real description text, then " + closeTag("antml:description") +
		", then " + openTag("antml:parameter", `name="acceptance"`) + " with the intended criteria, then " +
		closeTag("antml:parameter") + ", then " + closeTag("antml:invoke") + ".\n\n" +
		"The cause is client-side. The calling agent closed the `description` parameter with a wrong closing tag, so " +
		"the tool-call parser kept consuming and the entire remainder of the envelope was absorbed into the " +
		"`description` string value. tk stored precisely what it was handed.\n\n" +
		"Two independent signals were available and neither was used: a description whose tail is an unmistakable " +
		"truncated tool-call envelope, and a create call that set a description but left acceptance empty."

	id := createTicketID(t, session, map[string]any{
		"title":       "ticket_create silently accepts a malformed tool-call envelope",
		"description": description,
		"acceptance":  "The check rejects a fragment and this ticket still creates",
	})

	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_show",
		Arguments: map[string]any{"id": id},
	})
	if err != nil {
		t.Fatal(err)
	}
	var shown map[string]any
	json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &shown)
	if shown["description"] != description {
		t.Errorf("description round-tripped as %q", shown["description"])
	}
}

// emptyAcceptanceCases are the create shapes the empty-acceptance warning is
// held against: warn says whether the stored ticket has a description and no
// criteria.
var emptyAcceptanceCases = []struct {
	name string
	args map[string]any
	warn bool
}{
	{"description without acceptance", map[string]any{"title": "No criteria", "description": "Why it matters"}, true},
	// Prose, not a bullet: it is stored as criteria but parses to none.
	{"description with acceptance", map[string]any{"title": "Both", "description": "Why it matters", "acceptance": "What done means"}, false},
	{"neither", map[string]any{"title": "Stub"}, false},
	{"epic with a description", map[string]any{"title": "Container", "type": "epic", "description": "Why it matters"}, false},
	{"whitespace-only acceptance", map[string]any{"title": "Blank criteria", "description": "Why it matters", "acceptance": "   "}, true},
	// The section rides inside the description, as the CLI path sends it;
	// BodySections stores it as criteria, so the stored ticket is contracted.
	{"description carrying its own acceptance section", map[string]any{"title": "Embedded", "description": "Why it matters\n\n## Acceptance Criteria\n\n- Done when X.\n  verify: go test ./..."}, false},
	{"description carrying a criterion with no line", map[string]any{"title": "Embedded judged", "description": "Why it matters\n\n## Acceptance Criteria\n\n- Judged."}, false},
}

func TestCreateWarnsOnEmptyAcceptance(t *testing.T) {
	session := testServer(t)

	for _, tt := range emptyAcceptanceCases {
		t.Run(tt.name, func(t *testing.T) {
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "ticket_create",
				Arguments: tt.args,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("ticket_create error: %v", result.Content)
			}
			var created map[string]any
			json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &created)
			warning, _ := created["empty_acceptance_warning"].(string)
			if tt.warn && warning == "" {
				t.Errorf("create with a description and no acceptance carried no warning: %v", created)
			}
			if !tt.warn && warning != "" {
				t.Errorf("unexpected warning %q", warning)
			}
			if tt.warn && !strings.Contains(warning, created["id"].(string)) {
				t.Errorf("warning does not name the ticket: %q", warning)
			}
		})
	}
}

// The create response and the audit read the same ticket through one
// predicate, so the warning is present exactly when the audit reports
// empty-acceptance on the ticket it wrote.
func TestCreateEmptyAcceptanceWarningMatchesAudit(t *testing.T) {
	session := testServer(t)

	for _, tt := range emptyAcceptanceCases {
		t.Run(tt.name, func(t *testing.T) {
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
				Name:      "ticket_create",
				Arguments: tt.args,
			})
			if err != nil {
				t.Fatal(err)
			}
			if result.IsError {
				t.Fatalf("ticket_create error: %v", result.Content)
			}
			var created map[string]any
			json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &created)
			warning, _ := created["empty_acceptance_warning"].(string)

			audited := false
			audit, _ := showResult(t, session, map[string]any{"id": created["id"]})["audit"].(map[string]any)
			content, _ := audit["content"].([]any)
			for _, c := range content {
				if c.(map[string]any)["kind"] == string(ticket.ContentEmptyAcceptance) {
					audited = true
				}
			}
			if (warning != "") != audited {
				t.Errorf("empty_acceptance_warning present = %v, audit reports empty-acceptance = %v", warning != "", audited)
			}
		})
	}
}

// A numbered list stores verbatim and parses to no criteria; the response has
// to say so rather than look like a captured contract until ticket_verify.
const numberedAcceptance = "1. First.\n   verify: go test ./a\n2. Second.\n   verify: go test ./b\n3. Third.\n   verify: go test ./c"

func TestCreateWarnsOnUnparsedAcceptance(t *testing.T) {
	session := testServer(t)

	tests := []struct {
		name string
		args map[string]any
		warn bool
	}{
		{"numbered list", map[string]any{"title": "Numbered", "description": "Why it matters", "acceptance": numberedAcceptance}, true},
		{"numbered list carried by the description", map[string]any{"title": "Embedded numbered", "description": "Why it matters\n\n## Acceptance Criteria\n\n" + numberedAcceptance}, true},
		{"indented dash bullets", map[string]any{"title": "Indented", "description": "Why it matters", "acceptance": "  - First.\n    verify: go test ./a\n  - Second.\n    verify: go test ./b"}, true},
		{"dash bullets", map[string]any{"title": "Bulleted", "description": "Why it matters", "acceptance": "- First.\n  verify: go test ./a"}, false},
		{"no acceptance", map[string]any{"title": "Uncontracted", "description": "Why it matters"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			created := callObject(t, session, "ticket_create", tt.args)
			warning, _ := created["unparsed_acceptance_warning"].(string)
			if tt.warn && !strings.Contains(warning, created["id"].(string)) {
				t.Fatalf("unparsed_acceptance_warning = %q, want one naming %v", warning, created["id"])
			}
			if !tt.warn && warning != "" {
				t.Errorf("unexpected unparsed_acceptance_warning %q", warning)
			}
			// Distinct from the no-acceptance case: one response never carries
			// both.
			if warning != "" && created["empty_acceptance_warning"] != nil {
				t.Errorf("response carries both unparsed and empty acceptance warnings: %v", created)
			}
		})
	}
}

func TestEditWarnsOnUnparsedAcceptance(t *testing.T) {
	session := testServer(t)
	id := createTicketID(t, session, map[string]any{"title": "Edited", "description": "Why it matters", "acceptance": "- First.\n  verify: go test ./a"})

	edited := callObject(t, session, "ticket_edit", map[string]any{"id": id, "acceptance": numberedAcceptance})
	warning, _ := edited["unparsed_acceptance_warning"].(string)
	if !strings.Contains(warning, id) {
		t.Fatalf("unparsed_acceptance_warning = %q, want one naming %s", warning, id)
	}

	// An edit that writes no body section the criteria live in does not repeat
	// it.
	edited = callObject(t, session, "ticket_edit", map[string]any{"id": id, "title": "Retitled"})
	if w, _ := edited["unparsed_acceptance_warning"].(string); w != "" {
		t.Errorf("title-only edit carried unparsed_acceptance_warning %q", w)
	}

	edited = callObject(t, session, "ticket_edit", map[string]any{"id": id, "acceptance": "- First.\n  verify: go test ./a"})
	if w, _ := edited["unparsed_acceptance_warning"].(string); w != "" {
		t.Errorf("edit restoring dash bullets carried unparsed_acceptance_warning %q", w)
	}
}

// A verify line written for a shell is stored, since editing a legacy ticket
// carrying one must never fail, but the response says so while the author
// still holds the intent rather than leaving it to a refusal at verify time.
func TestCreateWarnsShellSyntaxVerify(t *testing.T) {
	session := testServer(t)

	created := callObject(t, session, "ticket_create", map[string]any{
		"title": "Shell form", "description": "Why it matters",
		"acceptance": "- Shell form.\n  verify: cd x && true",
	})
	id, _ := created["id"].(string)
	if id == "" {
		t.Fatalf("create returned no id: %v", created)
	}
	warning, _ := created["shell_syntax_warning"].(string)
	for _, want := range []string{id, "cd x && true", "`&&`"} {
		if !strings.Contains(warning, want) {
			t.Errorf("shell_syntax_warning %q does not name %q", warning, want)
		}
	}

	// The /capture grader shape carries its shell syntax inside a quoted
	// `bash -c` argument, as does any clean criterion: neither is reported.
	created = callObject(t, session, "ticket_create", map[string]any{
		"title": "Clean", "description": "Why it matters",
		"acceptance": "- Plain.\n  verify: go test ./...\n- Grader.\n  verify: bash -c 'o=$(go test ./... 2>&1); s=$?; [ \"$s\" -eq 0 ] && printf \"%s\\n\" \"$o\" | grep -q PASS'",
	})
	if w, ok := created["shell_syntax_warning"]; ok {
		t.Errorf("clean criteria carried shell_syntax_warning %v", w)
	}
}

func TestEditWarnsShellSyntaxVerify(t *testing.T) {
	session := testServer(t)
	id := createTicketID(t, session, map[string]any{"title": "Edited", "description": "Why it matters", "acceptance": "- First.\n  verify: go test ./a"})

	edited := callObject(t, session, "ticket_edit", map[string]any{"id": id, "acceptance": "- First.\n  verify: go test ./a | tail -5"})
	warning, _ := edited["shell_syntax_warning"].(string)
	for _, want := range []string{id, "go test ./a | tail -5", "`|`"} {
		if !strings.Contains(warning, want) {
			t.Errorf("shell_syntax_warning %q does not name %q", warning, want)
		}
	}

	// An edit that writes no body section the criteria live in does not repeat
	// it.
	edited = callObject(t, session, "ticket_edit", map[string]any{"id": id, "title": "Retitled"})
	if w, _ := edited["shell_syntax_warning"].(string); w != "" {
		t.Errorf("title-only edit carried shell_syntax_warning %q", w)
	}

	edited = callObject(t, session, "ticket_edit", map[string]any{"id": id, "acceptance": "- First.\n  verify: go test ./a"})
	if w, _ := edited["shell_syntax_warning"].(string); w != "" {
		t.Errorf("edit restoring a plain command carried shell_syntax_warning %q", w)
	}
}

// ─── Root, foreign children and the global graph over MCP ──────────────────

// activateCatalog writes the catalog that activates Root and cross-project
// parents over the named projects, and makes Root's directory: a catalogued
// namespace with no directory is one whose tickets are missing, which would
// leave every snapshot incomplete.
func activateCatalog(t *testing.T, root string, projects ...string) {
	t.Helper()
	body := "required_features: [root-namespace, cross-project-parents]\nnamespaces:\n  _root: {kind: root}\n"
	for _, p := range projects {
		body += "  " + p + ": {kind: project}\n"
	}
	if err := os.WriteFile(filepath.Join(root, "catalog.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "tickets", project.RootNamespace), 0o755); err != nil {
		t.Fatal(err)
	}
}

// callTool calls a tool and returns the result, failing on a transport error.
func callTool(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// callObject calls a tool expected to succeed and decodes its JSON object.
func callObject(t *testing.T, session *mcp.ClientSession, name string, args map[string]any) map[string]any {
	t.Helper()
	result := callTool(t, session, name, args)
	if result.IsError {
		t.Fatalf("%s error: %v", name, result.Content)
	}
	var resp map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &resp); err != nil {
		t.Fatalf("invalid JSON response: %v", err)
	}
	return resp
}

// errorText returns the text of a result expected to be an error.
func errorText(t *testing.T, result *mcp.CallToolResult, what string) string {
	t.Helper()
	if !result.IsError {
		t.Fatalf("%s should have been refused: %v", what, result.Content)
	}
	return result.Content[0].(*mcp.TextContent).Text
}

func TestCreateIntoRootGatedOnActivation(t *testing.T) {
	session, root := testCentralServer(t, "warp")

	refused := callTool(t, session, "ticket_create", map[string]any{"title": "An idea", "type": "feature", "project": project.RootNamespace})
	text := errorText(t, refused, "a create into Root before activation")
	if !strings.Contains(text, ticket.FeatureRootNamespace) {
		t.Errorf("refusal should name the activation marker %s, got: %s", ticket.FeatureRootNamespace, text)
	}

	activateCatalog(t, root, "warp")
	id := createTicketID(t, session, map[string]any{"title": "An idea", "type": "feature", "project": project.RootNamespace})
	if !strings.HasPrefix(id, project.RootNamespace+"/") {
		t.Errorf("id = %q, want a Root ticket", id)
	}
}

func TestCreateRefusesWithoutDestination(t *testing.T) {
	session, _ := testCentralServer(t, "warp")

	refused := callTool(t, session, "ticket_create", map[string]any{"title": "Nowhere", "type": "feature"})
	text := errorText(t, refused, "a create with no project, no repo and no default")
	if !strings.Contains(text, "no destination") || !strings.Contains(text, project.RootNamespace) {
		t.Errorf("refusal should name the remedy, got: %s", text)
	}
}

func TestListAllProjectsConflictsWithProject(t *testing.T) {
	session, _ := testCentralServerWithDefault(t, "warp", "warp", "loom")

	for _, tool := range []string{"ticket_list", "ticket_frontier", "ticket_ready", "ticket_blocked", "ticket_inbox"} {
		refused := callTool(t, session, tool, map[string]any{"all_projects": true, "project": "warp"})
		if text := errorText(t, refused, tool+" with all_projects and project"); !strings.Contains(text, "drop project or all_projects") {
			t.Errorf("%s: refusal should name the conflict, got: %s", tool, text)
		}
	}
	refused := callTool(t, session, "ticket_search", map[string]any{"query": "x", "all_projects": true, "project": "warp"})
	if text := errorText(t, refused, "ticket_search with all_projects and project"); !strings.Contains(text, "drop project or all_projects") {
		t.Errorf("ticket_search: refusal should name the conflict, got: %s", text)
	}
}

// foreignEpicFixture is an epic in warp with a child in warp, an open child in
// loom and a closed child in loom. Returns the epic's ID and the children by
// name.
func foreignEpicFixture(t *testing.T, session *mcp.ClientSession) (string, map[string]string) {
	t.Helper()
	epic := createTicketID(t, session, map[string]any{"title": "Cross-project epic", "type": "epic", "project": "warp"})
	children := map[string]string{
		"warp":   createTicketID(t, session, map[string]any{"title": "Warp child", "type": "feature", "project": "warp", "parent": epic}),
		"loom":   createTicketID(t, session, map[string]any{"title": "Loom child", "type": "feature", "project": "loom", "parent": epic}),
		"closed": createTicketID(t, session, map[string]any{"title": "Loom closed child", "type": "feature", "project": "loom", "parent": epic}),
	}
	editStatus(t, session, children["warp"], "open")
	editStatus(t, session, children["closed"], "closed")
	return epic, children
}

func parentOfResp(t *testing.T, resp map[string]any) (map[string]any, map[string]any) {
	t.Helper()
	parent, ok := resp["parent"].(map[string]any)
	if !ok {
		t.Fatalf("response carries no parent object: %v", resp)
	}
	counts, ok := parent["counts"].(map[string]any)
	if !ok {
		t.Fatalf("parent carries no counts: %v", parent)
	}
	return parent, counts
}

func TestListForeignChildrenUnderParent(t *testing.T) {
	session, root := testCentralServer(t, "warp", "loom")
	activateCatalog(t, root, "warp", "loom")
	epic, children := foreignEpicFixture(t, session)

	// Every namespace: both open children are rows, the closed one is not,
	// and the parent counts all three.
	resp := callObject(t, session, "ticket_list", map[string]any{"parent": epic, "all_projects": true})
	ids := listIDs(resp)
	if len(ids) != 2 || !ids[children["warp"]] || !ids[children["loom"]] {
		t.Errorf("all_projects rows = %v, want the warp and loom children", ids)
	}
	if resp["complete"] != true || resp["snapshot"] == "" {
		t.Errorf("complete = %v, snapshot = %v, want true and a token", resp["complete"], resp["snapshot"])
	}
	namespaces := fmt.Sprint(resp["namespaces"])
	for _, ns := range []string{"warp", "loom", project.RootNamespace} {
		if !strings.Contains(namespaces, ns) {
			t.Errorf("namespaces = %s, want %s read in full", namespaces, ns)
		}
	}
	parent, counts := parentOfResp(t, resp)
	if parent["id"] != epic || parent["type"] != "epic" || parent["status"] != "open" || parent["complete"] != true {
		t.Errorf("parent = %v, want the open, complete epic", parent)
	}
	if parent["children_total"] != 3.0 || counts["open"] != 1.0 || counts["backlog"] != 1.0 || counts["closed"] != 1.0 {
		t.Errorf("parent total = %v, counts = %v, want 3 children: 1 open, 1 backlog, 1 closed", parent["children_total"], counts)
	}

	// A project narrows the rows and nothing else: the parent still counts
	// every child in every namespace.
	resp = callObject(t, session, "ticket_list", map[string]any{"parent": epic, "project": "loom"})
	if ids := listIDs(resp); len(ids) != 1 || !ids[children["loom"]] {
		t.Errorf("project=loom rows = %v, want the open loom child alone", ids)
	}
	parent, counts = parentOfResp(t, resp)
	if parent["children_total"] != 3.0 || counts["closed"] != 1.0 {
		t.Errorf("project=loom parent total = %v, counts = %v, want the global 3 with 1 closed", parent["children_total"], counts)
	}

	// include_closed exposes the closed child the default hides; the parent's
	// closed count is the same either way.
	resp = callObject(t, session, "ticket_list", map[string]any{"parent": epic, "project": "loom", "include_closed": true})
	if ids := listIDs(resp); len(ids) != 2 || !ids[children["closed"]] {
		t.Errorf("include_closed rows = %v, want both loom children", ids)
	}
	if _, counts = parentOfResp(t, resp); counts["closed"] != 1.0 {
		t.Errorf("include_closed parent counts = %v, want 1 closed", counts)
	}

	// A bare parent with no project to make it relative to is refused, and an
	// unresolvable parent is a refusal rather than an empty list.
	_, bare := ticket.ParseNamespacedID(epic)
	refused := callTool(t, session, "ticket_list", map[string]any{"parent": bare})
	if text := errorText(t, refused, "a bare parent with no project"); !strings.Contains(text, "name the epic qualified as project/id") {
		t.Errorf("refusal should name the remedy, got: %s", text)
	}
	refused = callTool(t, session, "ticket_list", map[string]any{"parent": "warp/epic-nope-0000"})
	if text := errorText(t, refused, "an unresolvable parent"); !strings.Contains(text, "not found") {
		t.Errorf("refusal should say the parent was not found, got: %s", text)
	}
	// A bare parent is relative to the explicit project.
	resp = callObject(t, session, "ticket_list", map[string]any{"parent": bare, "project": "warp"})
	if ids := listIDs(resp); len(ids) != 1 || !ids[children["warp"]] {
		t.Errorf("bare parent in project=warp rows = %v, want the warp child", ids)
	}

	// Show: the children come from every namespace, and the counts agree with
	// the derived status off the same snapshot.
	shown := showTicket(t, session, epic)
	if shown["namespace"] != "warp" || shown["status"] != "open" || shown["complete"] != true {
		t.Errorf("show namespace = %v, status = %v, complete = %v, want warp, open, true", shown["namespace"], shown["status"], shown["complete"])
	}
	if shown["children_total"] != 3.0 {
		t.Errorf("children_total = %v, want 3", shown["children_total"])
	}
	counts, _ = shown["counts"].(map[string]any)
	if counts["open"] != 1.0 || counts["backlog"] != 1.0 || counts["closed"] != 1.0 {
		t.Errorf("show counts = %v, want 1 open, 1 backlog, 1 closed", counts)
	}
	byNS := map[string]int{}
	for _, c := range shown["children"].([]any) {
		child := c.(map[string]any)
		byNS[child["namespace"].(string)]++
		if child["id"] == children["closed"] && child["status"] != "closed" {
			t.Errorf("closed child shown as %v", child["status"])
		}
	}
	if byNS["warp"] != 1 || byNS["loom"] != 2 {
		t.Errorf("children by namespace = %v, want 1 warp and 2 loom", byNS)
	}
	if _, present := shown["diagnostics"]; present {
		t.Errorf("a complete show carries diagnostics: %v", shown["diagnostics"])
	}

	// A leaf's show names its namespace and no epic fields.
	leaf := showTicket(t, session, children["loom"])
	if leaf["namespace"] != "loom" {
		t.Errorf("leaf namespace = %v, want loom", leaf["namespace"])
	}
	for _, field := range []string{"children", "children_total", "counts", "complete", "relationship_issue"} {
		if _, present := leaf[field]; present {
			t.Errorf("leaf show carries %s: %v", field, leaf[field])
		}
	}
}

func TestListAndShowReportForeignIncompleteness(t *testing.T) {
	session, root := testCentralServer(t, "warp", "loom")
	activateCatalog(t, root, "warp", "loom")
	epic := createTicketID(t, session, map[string]any{"title": "Warp epic", "type": "epic", "project": "warp"})
	child := createTicketID(t, session, map[string]any{"title": "Warp child", "type": "feature", "project": "warp", "parent": epic})
	editStatus(t, session, child, "done")

	if err := os.WriteFile(filepath.Join(root, "tickets", "loom", "bad.md"), []byte("---\nid: [\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	resp := callObject(t, session, "ticket_list", map[string]any{"project": "warp"})
	if resp["complete"] != false {
		t.Errorf("complete = %v, want false with an unreadable file in another namespace", resp["complete"])
	}
	skipped := fmt.Sprint(resp["skipped_files"])
	if !strings.Contains(skipped, "bad.md") || !strings.Contains(skipped, "loom") {
		t.Errorf("skipped_files = %s, want the loom file kept in a project=warp view", skipped)
	}

	shown := showTicket(t, session, epic)
	if shown["complete"] != false || shown["status"] == "done" {
		t.Errorf("show complete = %v, status = %v, want false and not done over a partial read", shown["complete"], shown["status"])
	}
	diagnostics := fmt.Sprint(shown["diagnostics"])
	if !strings.Contains(diagnostics, "bad.md") {
		t.Errorf("diagnostics = %s, want the unreadable file named", diagnostics)
	}
	if counts, _ := shown["counts"].(map[string]any); counts["done"] != 1.0 {
		t.Errorf("counts = %v, want the done child still counted", counts)
	}
}

func TestListPaginationRejectsChangedSnapshot(t *testing.T) {
	session, _ := testCentralServer(t, "warp")
	var ids []string
	for _, title := range []string{"One", "Two", "Three"} {
		ids = append(ids, createTicketID(t, session, map[string]any{"title": title, "type": "feature", "project": "warp"}))
	}

	page1 := callObject(t, session, "ticket_list", map[string]any{"project": "warp", "limit": 2})
	token, _ := page1["snapshot"].(string)
	if len(token) != 64 {
		t.Fatalf("snapshot = %q, want a revision token", token)
	}
	if len(page1["tickets"].([]any)) != 2 {
		t.Fatalf("page 1 has %d rows, want 2", len(page1["tickets"].([]any)))
	}

	// The same token still serves while nothing changed.
	page2 := callObject(t, session, "ticket_list", map[string]any{"project": "warp", "limit": 2, "offset": 2, "snapshot": token})
	if page2["snapshot"] != token || len(page2["tickets"].([]any)) != 1 {
		t.Errorf("page 2 = %v, want 1 row under the same token", page2)
	}

	editStatus(t, session, ids[0], "open")

	refused := callTool(t, session, "ticket_list", map[string]any{"project": "warp", "limit": 2, "offset": 2, "snapshot": token})
	text := errorText(t, refused, "page 2 against a changed store")
	if !strings.Contains(text, "snapshot changed") || !strings.Contains(text, token) {
		t.Errorf("refusal should name the change and the old token, got: %s", text)
	}
	marker := "restart from offset 0 with snapshot "
	at := strings.Index(text, marker)
	if at < 0 {
		t.Fatalf("refusal should carry the new token, got: %s", text)
	}
	fresh := strings.TrimSpace(text[at+len(marker):])
	if len(fresh) != 64 || fresh == token {
		t.Fatalf("new token = %q, want a different revision", fresh)
	}

	restarted := callObject(t, session, "ticket_list", map[string]any{"project": "warp", "limit": 2, "snapshot": fresh})
	if restarted["snapshot"] != fresh || restarted["total"] != 3.0 {
		t.Errorf("restarted page = snapshot %v, total %v, want the new token and 3", restarted["snapshot"], restarted["total"])
	}
}

// A later page carries the first page's token or it is refused: with no token
// there is nothing to compare the store against, and the page would be cut
// from whatever revision is current.
func TestListPaginationRequiresSnapshotPastFirstPage(t *testing.T) {
	session, _ := testCentralServer(t, "warp")
	for _, title := range []string{"One", "Two", "Three"} {
		createTicketID(t, session, map[string]any{"title": title, "type": "feature", "project": "warp"})
	}

	page1 := callObject(t, session, "ticket_list", map[string]any{"project": "warp", "limit": 2})
	token, _ := page1["snapshot"].(string)
	if len(token) != 64 || len(page1["tickets"].([]any)) != 2 {
		t.Fatalf("page 1 = %v, want a token and 2 rows without one passed in", page1)
	}

	refused := callTool(t, session, "ticket_list", map[string]any{"project": "warp", "limit": 2, "offset": 2})
	text := errorText(t, refused, "page 2 without a snapshot token")
	if !strings.Contains(text, "offset 2 requires the snapshot token") || !strings.Contains(text, "restart from offset 0") {
		t.Errorf("refusal should name the missing token and the restart, got: %s", text)
	}

	page2 := callObject(t, session, "ticket_list", map[string]any{"project": "warp", "limit": 2, "offset": 2, "snapshot": token})
	if page2["snapshot"] != token || len(page2["tickets"].([]any)) != 1 {
		t.Errorf("page 2 = %v, want 1 row under the first page's token", page2)
	}
}

// Activating cross-project parents between two pages changes no ticket file,
// yet it moves the foreign children into the epic: the second page must be
// refused rather than served over a membership and a total the first page
// did not have.
func TestListPaginationRejectsActivationChangedBetweenPages(t *testing.T) {
	session, root := testCentralServer(t, "warp", "loom")
	activateCatalog(t, root, "warp", "loom")
	epic, _ := foreignEpicFixture(t, session)
	// Same catalog minus the one feature line, so the flip below is the only
	// thing that changes between the pages.
	unactivated := "required_features: [root-namespace]\nnamespaces:\n  _root: {kind: root}\n  warp: {kind: project}\n  loom: {kind: project}\n"
	if err := os.WriteFile(filepath.Join(root, "catalog.yaml"), []byte(unactivated), 0o644); err != nil {
		t.Fatal(err)
	}

	page1 := callObject(t, session, "ticket_list", map[string]any{"parent": epic, "all_projects": true, "include_closed": true, "limit": 1})
	token, _ := page1["snapshot"].(string)
	if len(token) != 64 || page1["total"] != 1.0 {
		t.Fatalf("page 1 = snapshot %q, total %v; want a token and the local child alone", token, page1["total"])
	}

	activateCatalog(t, root, "warp", "loom")

	refused := callTool(t, session, "ticket_list", map[string]any{"parent": epic, "all_projects": true, "include_closed": true, "limit": 1, "offset": 1, "snapshot": token})
	text := errorText(t, refused, "page 2 after cross-project parents were activated")
	if !strings.Contains(text, "snapshot changed") || !strings.Contains(text, token) {
		t.Errorf("refusal should name the change and the old token, got: %s", text)
	}
}

func TestFrontierParentAcrossProjects(t *testing.T) {
	session, root := testCentralServer(t, "warp", "loom")
	activateCatalog(t, root, "warp", "loom")
	epic := createTicketID(t, session, map[string]any{"title": "Frontier epic", "type": "epic", "project": "warp"})
	warpChild := createTicketID(t, session, map[string]any{"title": "Warp ready", "type": "feature", "project": "warp", "parent": epic})
	loomChild := createTicketID(t, session, map[string]any{"title": "Loom ready", "type": "feature", "project": "loom", "parent": epic})
	stray := createTicketID(t, session, map[string]any{"title": "Loom stray", "type": "feature", "project": "loom"})
	for _, id := range []string{warpChild, loomChild, stray} {
		editStatus(t, session, id, "ready")
	}

	resp := callObject(t, session, "ticket_frontier", map[string]any{"parent": epic, "all_projects": true})
	ids := listIDs(resp)
	if len(ids) != 2 || !ids[warpChild] || !ids[loomChild] {
		t.Errorf("frontier rows = %v, want the two children and not the stray", ids)
	}
	if resp["complete"] != true || len(fmt.Sprint(resp["snapshot"])) != 64 {
		t.Errorf("complete = %v, snapshot = %v, want true and a token", resp["complete"], resp["snapshot"])
	}
	parent, counts := parentOfResp(t, resp)
	if parent["id"] != epic || parent["children_total"] != 2.0 || counts["ready"] != 2.0 {
		t.Errorf("parent = %v, want 2 ready children", parent)
	}

	resp = callObject(t, session, "ticket_frontier", map[string]any{"parent": epic, "project": "loom"})
	if ids := listIDs(resp); len(ids) != 1 || !ids[loomChild] {
		t.Errorf("project=loom frontier rows = %v, want the loom child alone", ids)
	}
	if parent, _ := parentOfResp(t, resp); parent["children_total"] != 2.0 {
		t.Errorf("project=loom parent total = %v, want the global 2", parent["children_total"])
	}

	// all_projects sets the default project aside for every listing tool.
	withDefault, defaultRoot := testCentralServerWithDefault(t, "warp", "warp", "loom")
	activateCatalog(t, defaultRoot, "warp", "loom")
	loomReady := createTicketID(t, withDefault, map[string]any{"title": "Loom ready", "type": "feature", "project": "loom"})
	editStatus(t, withDefault, loomReady, "ready")
	if ids := frontierIDs(t, withDefault, map[string]any{}); len(ids) != 0 {
		t.Errorf("default-scoped frontier = %v, want none in warp", ids)
	}
	if ids := frontierIDs(t, withDefault, map[string]any{"all_projects": true}); len(ids) != 1 || ids[0] != loomReady {
		t.Errorf("all_projects frontier = %v, want the loom ticket", ids)
	}
	if ids := readyIDs(t, withDefault, map[string]any{"all_projects": true}); len(ids) != 1 || ids[0] != loomReady {
		t.Errorf("all_projects ready = %v, want the loom ticket", ids)
	}
}

func TestVerifyRefusesRootAndMissingCheckout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	session, root := testCentralServer(t, "alpha")
	activateCatalog(t, root, "alpha")
	acceptance := "- Passing check.\n  verify: /bin/echo ok\n"

	for _, tc := range []struct{ project, want string }{
		{project.RootNamespace, "Root has no repository"},
		{"alpha", "has no checkout registered on this machine"},
	} {
		id := createTicketID(t, session, map[string]any{"title": "Verify " + tc.project, "type": "feature", "project": tc.project, "acceptance": acceptance})
		refused := callTool(t, session, "ticket_verify", map[string]any{"id": id})
		if text := errorText(t, refused, "ticket_verify on "+id); !strings.Contains(text, tc.want) {
			t.Errorf("%s: refusal = %s, want it to say %q", id, text, tc.want)
		}
		if shown := showTicket(t, session, id); shown["test_results"] != nil {
			t.Errorf("%s: a refused verify recorded results: %v", id, shown["test_results"])
		}
	}
}

func storeInfoVerifyPolicy(t *testing.T, session *mcp.ClientSession) map[string]any {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ticket_store_info",
		Arguments: map[string]any{},
	})
	if err != nil {
		t.Fatal(err)
	}
	if result.IsError {
		t.Fatalf("unexpected error: %v", result.Content)
	}
	var info map[string]any
	if err := json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &info); err != nil {
		t.Fatalf("invalid JSON: %v", err)
	}
	policy, ok := info["verify_policy"].(map[string]any)
	if !ok {
		t.Fatalf("verify_policy is not an object: %v", info["verify_policy"])
	}
	return policy
}

func TestStoreInfoVerifyPolicy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	cfg := project.Config{
		VerifyAllow: []string{"/bin/echo"},
		Projects:    map[string]project.ProjectConfig{"alpha": {VerifyTimeout: "5m"}},
	}
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}
	session, _ := testCentralServer(t, "alpha", "beta")

	policy := storeInfoVerifyPolicy(t, session)
	if got, _ := policy["allow"].([]any); len(got) != 1 || got[0] != "/bin/echo" {
		t.Errorf("allow = %v, want [/bin/echo]", policy["allow"])
	}
	timeouts, _ := policy["timeouts"].(map[string]any)
	for name, want := range map[string]string{"alpha": "5m0s", "beta": ticket.DefaultVerifyTimeout.String()} {
		entry, _ := timeouts[name].(map[string]any)
		if entry["timeout"] != want {
			t.Errorf("timeouts[%s] = %v, want %s", name, entry, want)
		}
	}

	// An unreadable config is the error with no list, never the defaults.
	path, err := project.ConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("verify_allow: [unclosed\n\t: :"), 0o600); err != nil {
		t.Fatal(err)
	}
	policy = storeInfoVerifyPolicy(t, session)
	if _, present := policy["allow"]; present || policy["allow_error"] == nil {
		t.Errorf("policy = %v, want allow_error and no allow", policy)
	}
}

func TestStoreInfoVerifyPolicyRereadsConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	if err := project.Save(project.Config{VerifyAllow: []string{"/bin/echo"}}); err != nil {
		t.Fatal(err)
	}
	session, _ := testCentralServer(t, "alpha")
	if got, _ := storeInfoVerifyPolicy(t, session)["allow"].([]any); len(got) != 1 || got[0] != "/bin/echo" {
		t.Fatalf("allow = %v, want [/bin/echo]", got)
	}

	if err := project.Save(project.Config{VerifyAllow: []string{"/bin/sh", "go"}}); err != nil {
		t.Fatal(err)
	}
	if got, _ := storeInfoVerifyPolicy(t, session)["allow"].([]any); len(got) != 2 || got[0] != "/bin/sh" {
		t.Errorf("allow after edit = %v, want [/bin/sh go] without a restart", got)
	}
}

func TestTicketCreateSimilarTickets(t *testing.T) {
	session := testServer(t)
	create := func(args map[string]any) map[string]any {
		t.Helper()
		result := callTool(t, session, "ticket_create", args)
		if result.IsError {
			t.Fatalf("ticket_create error: %v", result.Content)
		}
		var out map[string]any
		json.Unmarshal([]byte(result.Content[0].(*mcp.TextContent).Text), &out)
		return out
	}

	first := create(map[string]any{"title": "Swift test fails only under the tk MCP server"})
	if first["similar_tickets"] != nil || first["similar_tickets_warning"] != nil {
		t.Fatalf("first create reported similar: %v", first)
	}
	firstID := first["id"].(string)

	second := create(map[string]any{"title": "swift test fails only under tk MCP server"})
	if second["id"] == nil || second["id"] == "" {
		t.Fatalf("similar create was not stored: %v", second)
	}
	sim, _ := second["similar_tickets"].([]any)
	if len(sim) != 1 || sim[0].(map[string]any)["id"] != firstID {
		t.Fatalf("similar_tickets = %v, want %s", second["similar_tickets"], firstID)
	}
	if w, _ := second["similar_tickets_warning"].(string); w == "" {
		t.Fatal("missing similar_tickets_warning")
	}

	// Closed tickets are not offered.
	callTool(t, session, "ticket_edit", map[string]any{"id": firstID, "status": "closed"})
	callTool(t, session, "ticket_edit", map[string]any{"id": second["id"], "status": "closed"})
	third := create(map[string]any{"title": "Swift test fails only under tk MCP server"})
	if third["similar_tickets"] != nil || third["similar_tickets_warning"] != nil {
		t.Fatalf("closed tickets offered: %v", third)
	}
}
