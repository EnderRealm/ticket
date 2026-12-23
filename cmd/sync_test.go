package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// ticketFile is a ticket file the snapshot reads as a ticket: the fixtures
// that only exercise git can carry any bytes, but a cycle that merges reads
// the store back and reports what it cannot place.
func ticketFile(id, title, parent string) []byte {
	front := "---\nid: " + id + "\nstatus: ready\ntype: feature\npriority: 2\n"
	if parent != "" {
		front += "parent: " + parent + "\n"
	}
	return []byte(front + "---\n\n# " + title + "\n")
}

func setupGitRepo(t *testing.T) string {
	t.Helper()
	// Registered before TempDir so it can run after the removal; see
	// logRepoSurvived.
	var dir string
	t.Cleanup(func() { logRepoSurvived(t, dir) })
	dir = t.TempDir()
	runGit(t, dir, "init")
	runGit(t, dir, "config", "user.email", "test@test.com")
	runGit(t, dir, "config", "user.name", "test")
	// Initial commit so HEAD exists
	os.WriteFile(filepath.Join(dir, ".gitkeep"), []byte(""), 0o644)
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "initial")
	logGitTeardown(t, dir)
	return dir
}

// logGitTeardown and logRepoSurvived are diagnostic for
// ticket/testsyncparentrepo-intermittently-fails-caa3: TestSyncParentRepo once
// failed t.TempDir's cleanup with "unlinkat .../.git/objects/pack: directory
// not empty", meaning something was still writing into the repo while it was
// removed, and it never reproduced. Each logs what it finds and the processes
// lsof finds holding the repo open or as their cwd, so a recurrence names its
// writer. t.Logf surfaces only on failure or under -v.
//
// Cleanups run last-registered first, and the TempDir removal was registered on
// the test's first TempDir call, so logGitTeardown runs just before that
// removal. A fixture that only commits leaves objects/pack empty, so an entry
// there is a repack or gc that is not the test's own.
func logGitTeardown(t *testing.T, dir string) {
	t.Cleanup(func() {
		entries, err := os.ReadDir(filepath.Join(dir, ".git", "objects", "pack"))
		if err != nil || len(entries) == 0 {
			return
		}
		names := make([]string, len(entries))
		for i, e := range entries {
			names[i] = e.Name()
		}
		t.Logf("teardown: %s/.git/objects/pack not empty: %v", dir, names)
		logLsof(t, dir)
	})
}

// logRepoSurvived reports a repo dir that is still there after the TempDir
// removal. It is registered before the fixture's TempDir call, so it runs after
// the removal only when that call registered the removal, which is when it was
// the test's first. The testing package numbers a test's TempDirs from 001 and
// registers the removal on the call that creates their parent, so 001 is that
// case; any other dir means this runs before the removal and finds the repo
// there as a matter of course, so it reports nothing.
func logRepoSurvived(t *testing.T, dir string) {
	if filepath.Base(dir) != "001" {
		return
	}
	if _, err := os.Stat(dir); err != nil {
		return
	}
	var left []string
	filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if rel, relErr := filepath.Rel(dir, path); relErr == nil && rel != "." {
			left = append(left, rel)
		}
		return nil
	})
	t.Logf("teardown: %s survived the TempDir removal, leaving: %v", dir, left)
	logLsof(t, dir)
}

func logLsof(t *testing.T, dir string) {
	// lsof exits 1 when it finds nothing and can when it finds something, so
	// its output is read regardless of the error.
	out, err := exec.Command("lsof", "+D", dir).CombinedOutput()
	t.Logf("teardown: lsof +D %s (err=%v):\n%s", dir, err, out)
}

func TestSyncCommit(t *testing.T) {
	dir := setupGitRepo(t)

	// Create a ticket file under tickets/
	os.MkdirAll(filepath.Join(dir, "tickets", "proj"), 0o755)
	os.WriteFile(filepath.Join(dir, "tickets", "proj", "test-ticket.md"), []byte("---\ntitle: Test\n---\n"), 0o644)

	warning := syncCentralStore(context.Background(), dir)
	if warning != "" {
		t.Fatalf("syncCentralStore returned warning: %s", warning)
	}

	// Verify commit was created
	out, _ := execCommand("git", "-C", dir, "log", "--oneline", "-1")
	if out == "" {
		t.Fatal("expected a commit")
	}
	if !contains(out, "tk: sync tickets") {
		t.Errorf("commit message = %q, want 'tk: sync tickets'", out)
	}
}

func TestSyncNoOp(t *testing.T) {
	dir := setupGitRepo(t)

	// Count commits before
	before, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")

	warning := syncCentralStore(context.Background(), dir)
	if warning != "" {
		t.Fatalf("syncCentralStore returned warning: %s", warning)
	}

	// Count commits after — should be the same
	after, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")
	if before != after {
		t.Errorf("commit count changed from %s to %s on no-op sync", before, after)
	}
}

func TestSyncPush(t *testing.T) {
	// Set up a bare remote and a working repo
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare")

	dir := setupGitRepo(t)
	runGit(t, dir, "remote", "add", "origin", bare)
	runGit(t, dir, "push", "-u", "origin", "HEAD")

	// Create a file and sync
	os.MkdirAll(filepath.Join(dir, "tickets"), 0o755)
	os.WriteFile(filepath.Join(dir, "tickets", "pushed-ticket.md"), []byte("---\ntitle: Pushed\n---\n"), 0o644)

	warning := syncCentralStore(context.Background(), dir)
	if warning != "" {
		t.Fatalf("syncCentralStore returned warning: %s", warning)
	}

	// Verify the commit was pushed by checking the bare repo
	out, _ := execCommand("git", "-C", bare, "log", "--oneline", "-1")
	if !contains(out, "tk: sync tickets") {
		t.Errorf("bare repo HEAD = %q, expected sync commit", out)
	}
}

func TestSyncPushConflict(t *testing.T) {
	// Set up bare remote
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare")

	// Clone A (our sync repo)
	repoA := setupGitRepo(t)
	runGit(t, repoA, "remote", "add", "origin", bare)
	runGit(t, repoA, "push", "-u", "origin", "HEAD")

	// Clone B (simulates another writer)
	repoB := t.TempDir()
	exec.Command("git", "clone", bare, repoB).Run()
	exec.Command("git", "-C", repoB, "config", "user.email", "other@test.com").Run()
	exec.Command("git", "-C", repoB, "config", "user.name", "other").Run()
	os.WriteFile(filepath.Join(repoB, "conflict.md"), []byte("from B"), 0o644)
	exec.Command("git", "-C", repoB, "add", "-A").Run()
	exec.Command("git", "-C", repoB, "commit", "-m", "from B").Run()
	exec.Command("git", "-C", repoB, "push").Run()

	// Now sync from A — push should fail, pull --rebase should succeed
	os.MkdirAll(filepath.Join(repoA, "tickets"), 0o755)
	os.WriteFile(filepath.Join(repoA, "tickets", "local-ticket.md"), []byte("from A"), 0o644)

	warning := syncCentralStore(context.Background(), repoA)
	// Should succeed after rebase (no actual conflict in file content)
	if warning != "" {
		t.Logf("warning (may be expected): %s", warning)
	}

	// Verify both commits are in the bare repo
	out, _ := execCommand("git", "-C", bare, "log", "--oneline")
	if !contains(out, "from B") {
		t.Error("bare repo missing commit from B")
	}
	if !contains(out, "tk: sync tickets") {
		t.Error("bare repo missing sync commit")
	}
}

func TestSyncParentRepo(t *testing.T) {
	// Create a parent repo with a tickets subdirectory
	parent := setupGitRepo(t)
	ticketsDir := filepath.Join(parent, "tickets", "myproject")
	os.MkdirAll(ticketsDir, 0o755)

	// Write a ticket in the subdirectory
	os.WriteFile(filepath.Join(ticketsDir, "sub-ticket.md"), []byte("---\ntitle: Sub\n---\n"), 0o644)

	// findGitRoot from the tickets subdir should return the parent
	gitRoot, err := findGitRoot(ticketsDir)
	if err != nil {
		t.Fatalf("findGitRoot: %v", err)
	}
	if gitRoot != parent {
		// On macOS, paths may differ due to /private prefix
		evalParent, _ := filepath.EvalSymlinks(parent)
		if gitRoot != evalParent {
			t.Errorf("findGitRoot = %q, want %q", gitRoot, parent)
		}
	}

	// The store root here is the repo root, so syncing it is the same directory
	// findGitRoot resolved above; syncCentralStore now takes the store root, not
	// that resolved toplevel.
	warning := syncCentralStore(context.Background(), parent)
	if warning != "" {
		t.Fatalf("syncCentralStore returned warning: %s", warning)
	}

	// Verify the ticket file was committed
	out, _ := execCommand("git", "-C", gitRoot, "log", "--oneline", "-1")
	if !contains(out, "tk: sync tickets") {
		t.Errorf("commit message = %q, want sync commit", out)
	}
}

// nestedStore builds a store root inside an enclosing repo that has a bare
// remote, and returns the enclosing repo's root, the store root and the bare
// remote. The enclosing repo carries work in flight the sync must not touch: a
// staged file, a modified tracked file and an untracked file.
func nestedStore(t *testing.T) (parent, storeRoot, bare string) {
	t.Helper()
	bare = t.TempDir()
	runGit(t, bare, "init", "--bare")

	parent = setupGitRepo(t)
	runGit(t, parent, "remote", "add", "origin", bare)
	os.WriteFile(filepath.Join(parent, "tracked.txt"), []byte("v1\n"), 0o644)
	runGit(t, parent, "add", "-A")
	runGit(t, parent, "commit", "-m", "add tracked")
	runGit(t, parent, "push", "-u", "origin", "HEAD")

	storeRoot = filepath.Join(parent, "store")
	os.MkdirAll(filepath.Join(storeRoot, "tickets", "proj"), 0o755)

	os.WriteFile(filepath.Join(parent, "staged.txt"), []byte("staged\n"), 0o644)
	runGit(t, parent, "add", "--", "staged.txt")
	os.WriteFile(filepath.Join(parent, "tracked.txt"), []byte("v2\n"), 0o644)
	os.WriteFile(filepath.Join(parent, "untracked.txt"), []byte("untracked\n"), 0o644)
	return parent, storeRoot, bare
}

func TestSyncNestedStoreCommitsAndPushesOnlyStorePaths(t *testing.T) {
	parent, storeRoot, bare := nestedStore(t)

	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)
	os.WriteFile(filepath.Join(storeRoot, "config.yaml"), []byte("projects: {}\n"), 0o644)

	warning := syncCentralStore(context.Background(), storeRoot)
	if warning != "" {
		t.Fatalf("syncCentralStore returned warning: %s", warning)
	}

	logOut, _ := execCommand("git", "-C", parent, "log", "--oneline", "-1")
	if !contains(logOut, "tk: sync tickets") {
		t.Fatalf("HEAD = %q, want sync commit", logOut)
	}

	// The commit carries the store's paths and nothing else.
	committed, _ := execCommand("git", "-C", parent, "show", "--pretty=format:", "--name-only", "HEAD")
	for _, want := range []string{"store/config.yaml", "store/tickets/proj/nested.md"} {
		if !contains(committed, want) {
			t.Errorf("sync commit missing %s, got %q", want, committed)
		}
	}
	for _, unwanted := range []string{"staged.txt", "tracked.txt", "untracked.txt"} {
		if contains(committed, unwanted) {
			t.Errorf("sync commit swept up %s: %q", unwanted, committed)
		}
	}

	// A pathspec'd commit leaves the rest of the index alone.
	staged, _ := execCommand("git", "-C", parent, "diff", "--cached", "--name-only")
	if !contains(staged, "staged.txt") {
		t.Errorf("staged.txt no longer staged after sync, index = %q", staged)
	}
	modified, _ := execCommand("git", "-C", parent, "diff", "--name-only")
	if !contains(modified, "tracked.txt") {
		t.Errorf("tracked.txt no longer modified after sync, worktree = %q", modified)
	}
	untracked, _ := execCommand("git", "-C", parent, "ls-files", "--others", "--exclude-standard")
	if !contains(untracked, "untracked.txt") {
		t.Errorf("untracked.txt no longer untracked after sync, got %q", untracked)
	}

	// The push path is exercised: assert what actually landed in the remote.
	pushed, _ := execCommand("git", "-C", bare, "show", "--pretty=format:", "--name-only", "HEAD")
	if !contains(pushed, "store/tickets/proj/nested.md") {
		t.Errorf("bare repo HEAD missing the store's ticket, got %q", pushed)
	}
	tree, _ := execCommand("git", "-C", bare, "ls-tree", "-r", "--name-only", "HEAD")
	for _, unwanted := range []string{"staged.txt", "untracked.txt"} {
		if contains(tree, unwanted) {
			t.Errorf("bare repo contains the enclosing repo's %s: %q", unwanted, tree)
		}
	}
	blob, _ := execCommand("git", "-C", bare, "show", "HEAD:tracked.txt")
	if trimNL(blob) != "v1" {
		t.Errorf("bare repo tracked.txt = %q, want the unmodified v1", blob)
	}
}

// pushFromOtherClone writes name in a second clone of bare and pushes it,
// leaving every other repo on that remote behind its upstream — the routine
// case where another machine synced first and the local push is rejected.
func pushFromOtherClone(t *testing.T, bare, name, content string) {
	t.Helper()
	other := t.TempDir()
	runGit(t, other, "clone", bare, ".")
	runGit(t, other, "config", "user.email", "other@test.com")
	runGit(t, other, "config", "user.name", "other")
	os.MkdirAll(filepath.Dir(filepath.Join(other, name)), 0o755)
	os.WriteFile(filepath.Join(other, name), []byte(content), 0o644)
	runGit(t, other, "add", "-A")
	runGit(t, other, "commit", "-m", "from other")
	runGit(t, other, "push")
}

// assertEnclosingRepoUntouched checks the enclosing repo is exactly as
// nestedStore left it: same branch, same HEAD, and the work in flight still
// staged, modified and untracked with its contents intact.
func assertEnclosingRepoUntouched(t *testing.T, parent, branch, head string) {
	t.Helper()
	if now, _ := execCommand("git", "-C", parent, "rev-parse", "--abbrev-ref", "HEAD"); now != branch {
		t.Errorf("enclosing repo branch = %q, want %q", now, branch)
	}
	if now, _ := execCommand("git", "-C", parent, "rev-parse", "HEAD"); now != head {
		t.Errorf("enclosing repo HEAD = %q, want the unrebased %q", now, head)
	}
	if stash, _ := execCommand("git", "-C", parent, "stash", "list"); stash != "" {
		t.Errorf("sync stashed the enclosing repo's worktree: %q", stash)
	}
	staged, _ := execCommand("git", "-C", parent, "diff", "--cached", "--name-only")
	if !contains(staged, "staged.txt") {
		t.Errorf("staged.txt no longer staged, index = %q", staged)
	}
	if blob, _ := execCommand("git", "-C", parent, "show", ":staged.txt"); trimNL(blob) != "staged" {
		t.Errorf("staged staged.txt = %q, want %q", blob, "staged")
	}
	if data, err := os.ReadFile(filepath.Join(parent, "tracked.txt")); err != nil || string(data) != "v2\n" {
		t.Errorf("tracked.txt = %q (%v), want the uncommitted v2", string(data), err)
	}
	if data, err := os.ReadFile(filepath.Join(parent, "untracked.txt")); err != nil || string(data) != "untracked\n" {
		t.Errorf("untracked.txt = %q (%v), want it left alone", string(data), err)
	}
}

func TestSyncNestedStoreRefusesRebaseWhenPushWouldBeRejected(t *testing.T) {
	parent, storeRoot, bare := nestedStore(t)
	pushFromOtherClone(t, bare, "from-other.txt", "from other\n")

	// A ticket to publish, so the cycle wants the remote. Ungated, this is the
	// routine nested case: the push is rejected and `pull --rebase --autostash`
	// then stashes the enclosing repo owner's whole worktree and rebases their
	// branch, unattended on tk serve's loop. Gated, the pre-flight pull refuses
	// before the push is attempted at all; the rejection retry goes through the
	// same choke point, covered directly below.
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)

	branch, _ := execCommand("git", "-C", parent, "rev-parse", "--abbrev-ref", "HEAD")
	head, _ := execCommand("git", "-C", parent, "rev-parse", "HEAD")

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync blocked") || !contains(warning, "refusing to rebase") {
		t.Fatalf("expected the nested-store rebase refusal, got %q", warning)
	}
	if !contains(warning, "reconcile the divergence") {
		t.Errorf("warning does not say what to do about it: %q", warning)
	}
	if blocked := readSyncBlocked(storeRoot); blocked != warning {
		t.Errorf("marker = %q, want the warning %q", blocked, warning)
	}

	assertEnclosingRepoUntouched(t, parent, branch, head)
	if _, err := os.Stat(filepath.Join(parent, "from-other.txt")); err == nil {
		t.Error("sync rebased the enclosing repo onto its upstream")
	}
}

func TestSyncNestedStoreGatesPreflightPull(t *testing.T) {
	parent, storeRoot, bare := nestedStore(t)
	pushFromOtherClone(t, bare, "from-other.txt", "from other\n")

	// Nothing of the store's to push: the pre-flight pull is the only thing
	// reaching for the remote, and it is gated on the same terms.
	branch, _ := execCommand("git", "-C", parent, "rev-parse", "--abbrev-ref", "HEAD")
	head, _ := execCommand("git", "-C", parent, "rev-parse", "HEAD")

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync blocked") || !contains(warning, "refusing to rebase") {
		t.Fatalf("expected the nested-store rebase refusal, got %q", warning)
	}
	if blocked := readSyncBlocked(storeRoot); blocked == "" {
		t.Error("expected .tk-sync-blocked marker in the store root")
	}

	assertEnclosingRepoUntouched(t, parent, branch, head)

	// And the marker stands while the divergence does, rather than being
	// cleared at the top of the next cycle and rewritten moments later.
	if syncBlockResolved(storeRoot) {
		t.Error("blocked marker reported resolved while the repo is still behind")
	}
	if warning := syncCentralStore(context.Background(), storeRoot); !contains(warning, "refusing to rebase") {
		t.Errorf("second cycle = %q, want the refusal again", warning)
	}

	// A marker from the retry path is the same refusal with the failed push's
	// output appended, so the hold cannot be keyed on the whole message.
	writeSyncBlocked(storeRoot, readSyncBlocked(storeRoot)+" (git push failed: rejected)")
	if syncBlockResolved(storeRoot) {
		t.Error("a retry-path marker was not held while the repo is still behind")
	}

	// The hold covers only the marker this gate wrote. One left by any other
	// cause — a fetch failure, a gitignored store, a staged conflict marker —
	// still clears once that cause is gone, so the user who fixed it is told the
	// reason that actually applies now rather than the stale one forever.
	writeSyncBlocked(storeRoot, "sync blocked: git fetch failed (some earlier cause)")
	if !syncBlockResolved(storeRoot) {
		t.Error("an unrelated blocked marker was held by the nested-store gate")
	}
	if warning := syncCentralStore(context.Background(), storeRoot); !contains(warning, "refusing to rebase") {
		t.Errorf("third cycle = %q, want the stale marker replaced by the current reason", warning)
	}
	if blocked := readSyncBlocked(storeRoot); !contains(blocked, "refusing to rebase") {
		t.Errorf("marker = %q, want it replaced by the current reason", blocked)
	}
}

func TestPullRebaseAutostashRefusesNestedStore(t *testing.T) {
	parent, storeRoot, bare := nestedStore(t)
	pushFromOtherClone(t, bare, "from-other.txt", "from other\n")
	runGit(t, parent, "fetch")

	branch, _ := execCommand("git", "-C", parent, "rev-parse", "--abbrev-ref", "HEAD")
	head, _ := execCommand("git", "-C", parent, "rev-parse", "HEAD")

	// The post-push-failure retry calls this directly, so the gate lives here
	// rather than at either call site. The push output it hands down is written
	// by the remote and its hooks, and lands in a marker `tk status` prints on
	// every later run, so it is filtered here too.
	msg := pullRebaseAutostash(storeRoot, "fatal: rejected\nsync status:   ok\n")
	if !contains(msg, "refusing to rebase") {
		t.Fatalf("pullRebaseAutostash = %q, want the nested-store refusal", msg)
	}
	if !contains(msg, "git push failed") {
		t.Errorf("message drops why the push failed: %q", msg)
	}
	if strings.ContainsAny(msg, "\n\r") {
		t.Errorf("push output reaches the message with its line breaks intact: %q", msg)
	}
	if blocked := readSyncBlocked(storeRoot); strings.ContainsAny(blocked, "\n\r") {
		t.Errorf("marker carries the push output's line breaks: %q", blocked)
	}
	assertEnclosingRepoUntouched(t, parent, branch, head)
}

func TestFetchBehindSanitizesFetchFailure(t *testing.T) {
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare")

	// The remote is taken away under the store, so the fetch fails with the
	// multi-line transport output git puts on stderr — which lands in the marker
	// `tk status` prints back on every later run.
	dir := setupGitRepo(t)
	runGit(t, dir, "remote", "add", "origin", bare)
	runGit(t, dir, "push", "-u", "origin", "HEAD")
	if err := os.Rename(bare, bare+".gone"); err != nil {
		t.Fatalf("rename bare remote: %v", err)
	}

	_, msg := fetchBehind(context.Background(), dir, "")
	if !contains(msg, "git fetch failed") {
		t.Fatalf("expected the fetch failure, got %q", msg)
	}
	if strings.ContainsAny(msg, "\n\r") {
		t.Errorf("fetch output reaches the message with its line breaks intact: %q", msg)
	}
	if blocked := readSyncBlocked(dir); strings.ContainsAny(blocked, "\n\r") {
		t.Errorf("marker carries the fetch output's line breaks: %q", blocked)
	}
}

func TestPullRebaseAutostashSanitizesPullFailure(t *testing.T) {
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare")

	// The store is its own toplevel, so the gate lets the rebase run; the
	// upstream it fetched conflicts with a local commit, and git fails with the
	// multi-line output that lands in the marker `tk status` prints back on
	// every run.
	dir := setupGitRepo(t)
	runGit(t, dir, "remote", "add", "origin", bare)
	runGit(t, dir, "push", "-u", "origin", "HEAD")
	pushFromOtherClone(t, bare, "notes.md", "from other\n")
	os.WriteFile(filepath.Join(dir, "notes.md"), []byte("from here\n"), 0o644)
	runGit(t, dir, "add", "notes.md")
	runGit(t, dir, "commit", "-m", "local")
	runGit(t, dir, "fetch")

	msg := pullRebaseAutostash(dir, "")
	if !contains(msg, "sync blocked") || !contains(msg, "rebase --autostash failed") {
		t.Fatalf("expected the pull failure, got %q", msg)
	}
	if strings.ContainsAny(msg, "\n\r") {
		t.Errorf("pull output reaches the message with its line breaks intact: %q", msg)
	}
	if blocked := readSyncBlocked(dir); strings.ContainsAny(blocked, "\n\r") {
		t.Errorf("marker carries the pull output's line breaks: %q", blocked)
	}
}

// A branch with no upstream has no branch to push to by name, and a bare push
// follows push.default: under matching it would publish every branch the
// remote also has, another branch's work in progress among them. The ticket
// edit is committed and the cycle pushes nothing, reporting the missing
// upstream, with no marker and no rebase of the enclosing repo.
func TestSyncWithoutUpstreamPushesNothing(t *testing.T) {
	parent, storeRoot, bare := nestedStore(t)
	runGit(t, parent, "config", "push.default", "matching")
	runGit(t, parent, "push", "-q", "origin", "HEAD:refs/heads/other")
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, parent, "worktree", "add", "-q", "-b", "other", other, "origin/other")
	os.WriteFile(filepath.Join(other, "wip.txt"), []byte("work in progress\n"), 0o644)
	runGit(t, other, "add", "--", "wip.txt")
	runGit(t, other, "commit", "-q", "-m", "work in progress")
	runGit(t, parent, "branch", "--unset-upstream")
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)

	branch, _ := execCommand("git", "-C", parent, "rev-parse", "--abbrev-ref", "HEAD")
	head, _ := execCommand("git", "-C", parent, "rev-parse", "HEAD")
	remoteBranch, _ := execCommand("git", "-C", bare, "rev-parse", "refs/heads/"+trimNL(branch))
	remoteOther, _ := execCommand("git", "-C", bare, "rev-parse", "refs/heads/other")

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "1 ticket commit(s) unpushed") || !contains(warning, "has no upstream; set one with git push -u") {
		t.Errorf("warning = %q, want the unpushed ticket commit and the missing upstream reported", warning)
	}
	if contains(warning, "refusing to rebase") {
		t.Errorf("warning = %q, want no rebase attempted", warning)
	}
	if blocked := readSyncBlocked(storeRoot); blocked != "" {
		t.Errorf("marker = %q, want none for a push that never ran", blocked)
	}
	if now, _ := execCommand("git", "-C", bare, "rev-parse", "refs/heads/"+trimNL(branch)); now != remoteBranch {
		t.Errorf("sync pushed the branch with no upstream: the remote's %s moved from %s to %s", trimNL(branch), trimNL(remoteBranch), trimNL(now))
	}
	if now, _ := execCommand("git", "-C", bare, "rev-parse", "refs/heads/other"); now != remoteOther {
		t.Errorf("sync pushed another branch: the remote's other moved from %s to %s", trimNL(remoteOther), trimNL(now))
	}

	// The store's own commit is the only thing added to the enclosing branch,
	// and its work in flight is untouched.
	if now, _ := execCommand("git", "-C", parent, "rev-parse", "--abbrev-ref", "HEAD"); now != branch {
		t.Errorf("enclosing repo branch = %q, want %q", now, branch)
	}
	if base, _ := execCommand("git", "-C", parent, "rev-parse", "HEAD~1"); base != head {
		t.Errorf("HEAD~1 = %q, want the unrebased %q", base, head)
	}
	if stash, _ := execCommand("git", "-C", parent, "stash", "list"); stash != "" {
		t.Errorf("sync stashed the enclosing repo's worktree: %q", stash)
	}
	if data, _ := os.ReadFile(filepath.Join(parent, "tracked.txt")); string(data) != "v2\n" {
		t.Errorf("tracked.txt = %q, want the uncommitted v2", string(data))
	}
}

func TestSyncLogsAutostashPopConflictOutsideStore(t *testing.T) {
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare")

	// The store root is the repo's own toplevel — the only shape the rebase
	// pull still runs in.
	storeRoot := setupGitRepo(t)
	os.MkdirAll(filepath.Join(storeRoot, "tickets", "proj"), 0o755)
	os.WriteFile(filepath.Join(storeRoot, "notes.md"), []byte("l1\nl2\nl3\n"), 0o644)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "seed.md"), ticketFile("seed", "Seed", ""), 0o644)
	runGit(t, storeRoot, "add", "-A")
	runGit(t, storeRoot, "commit", "-m", "seed")
	runGit(t, storeRoot, "remote", "add", "origin", bare)
	runGit(t, storeRoot, "push", "-u", "origin", "HEAD")

	// Another machine rewrites the same lines of notes.md that are modified
	// here uncommitted, so sync's own autostash pop conflicts — and
	// `pull --rebase --autostash` still exits 0.
	pushFromOtherClone(t, bare, "notes.md", "l1\nfrom other\nl3\n")
	os.WriteFile(filepath.Join(storeRoot, "notes.md"), []byte("l1\nlocal\nl3\n"), 0o644)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "new.md"), ticketFile("new", "New", ""), 0o644)

	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	warning := syncCentralStore(context.Background(), storeRoot)

	if unmerged, _ := execCommand("git", "-C", storeRoot, "ls-files", "-u"); !contains(unmerged, "notes.md") {
		t.Fatalf("expected the autostash pop to have conflicted, ls-files -u = %q", unmerged)
	}
	// The conflict is outside centralStorePaths, so the store keeps syncing.
	if warning != "" {
		t.Errorf("store sync blocked on a conflict outside its own paths: %s", warning)
	}
	if blocked := readSyncBlocked(storeRoot); blocked != "" {
		t.Errorf("blocked marker written for a conflict outside the store's paths: %q", blocked)
	}
	// But the repo's owner gets a line naming what sync left conflicted.
	if !contains(logs.String(), "notes.md") {
		t.Errorf("no log line naming the conflicted path, log = %q", logs.String())
	}
}

func TestPullRebaseAutostashFailureLogsUnmergedPathOutsideStore(t *testing.T) {
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare")

	storeRoot := setupGitRepo(t)
	os.WriteFile(filepath.Join(storeRoot, "notes.md"), []byte("l1\nl2\nl3\n"), 0o644)
	runGit(t, storeRoot, "add", "-A")
	runGit(t, storeRoot, "commit", "-m", "seed")
	runGit(t, storeRoot, "remote", "add", "origin", bare)
	runGit(t, storeRoot, "push", "-u", "origin", "HEAD")

	// The owner's own stash pop conflicts in notes.md. That leaves no MERGE_HEAD,
	// so the pre-flight state guard passes it. Another machine's push puts the
	// branch behind, so the cycle pulls before checkUnmergedPaths or the commit
	// runs — and git refuses the pull outright, with output that names no file.
	os.WriteFile(filepath.Join(storeRoot, "notes.md"), []byte("l1\nstashed\nl3\n"), 0o644)
	runGit(t, storeRoot, "stash")
	os.WriteFile(filepath.Join(storeRoot, "notes.md"), []byte("l1\ncommitted\nl3\n"), 0o644)
	runGit(t, storeRoot, "commit", "-am", "committed")
	if err := exec.Command("git", "-C", storeRoot, "stash", "pop").Run(); err == nil {
		t.Fatal("expected the stash pop to conflict")
	}
	pushFromOtherClone(t, bare, "other.md", "from other\n")

	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	warning := syncCentralStore(context.Background(), storeRoot)

	if !contains(warning, "rebase --autostash failed") {
		t.Fatalf("expected the pull failure, got %q", warning)
	}
	if blocked := readSyncBlocked(storeRoot); !contains(blocked, "rebase --autostash failed") {
		t.Errorf("marker = %q, want the pull failure", blocked)
	}
	if unmerged, _ := execCommand("git", "-C", storeRoot, "ls-files", "-u"); !contains(unmerged, "notes.md") {
		t.Fatalf("expected notes.md still unmerged after the failed pull, ls-files -u = %q", unmerged)
	}
	if !contains(logs.String(), "notes.md") {
		t.Errorf("no log line naming the unmerged path the failed pull left, log = %q", logs.String())
	}
}

func TestInsideCentralStorePaths(t *testing.T) {
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"tickets/proj/ticket-7cd2.md", true},
		{"tickets/", true},
		{"config.yaml", true},
		{"catalog.yaml", true},
		// Near misses: the directory entry matches by prefix and the file entry
		// exactly, so neither of these is the store's.
		{"ticketsX/y.md", false},
		{"config.yaml.bak", false},
		{"notes.md", false},
		{"../outside.txt", false},
	} {
		if got := insideCentralStorePaths(tc.path); got != tc.want {
			t.Errorf("insideCentralStorePaths(%q) = %v, want %v", tc.path, got, tc.want)
		}
	}
}

func TestLogForeignUnmergedPathsExcludesStorePaths(t *testing.T) {
	dir := setupGitRepo(t)

	// Three unmerged entries, the shape an autostash pop leaves: two in the
	// store's own paths under names that exercise both ways git can hand a path
	// back encoded — a non-ASCII one, which slugifyTitle produces so tk writes
	// them itself, and one holding control characters, which git permits and a
	// ticket file arriving over git from another machine can carry — and one
	// outside them. Synthesized through the index the way
	// TestSyncRefusesUnmergedPaths does, NUL-delimited so the second name
	// survives the feed.
	unicodeName := "tickets/proj/ticket-über-7cd2.md"
	controlName := "tickets/proj/ticket-\nsync status:   ok\n-7cd2.md"
	os.MkdirAll(filepath.Join(dir, "tickets", "proj"), 0o755)
	os.WriteFile(filepath.Join(dir, "blob-a"), []byte("ours\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "blob-b"), []byte("theirs\n"), 0o644)
	oursSHA, _ := execCommand("git", "-C", dir, "hash-object", "-w", "blob-a")
	theirsSHA, _ := execCommand("git", "-C", dir, "hash-object", "-w", "blob-b")

	idx := ""
	for _, p := range []string{unicodeName, controlName, "notes.md"} {
		idx += "100644 " + trimNL(oursSHA) + " 2\t" + p + "\x00"
		idx += "100644 " + trimNL(theirsSHA) + " 3\t" + p + "\x00"
	}
	cmd := exec.Command("git", "-C", dir, "update-index", "-z", "--index-info")
	cmd.Stdin = strings.NewReader(idx)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v (%s)", err, string(out))
	}

	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	logForeignUnmergedPaths(dir)

	if !contains(logs.String(), "notes.md") {
		t.Errorf("log does not name the conflicted path outside the store: %q", logs.String())
	}
	if contains(logs.String(), "left unmerged paths") {
		t.Errorf("log claims the pull caused what it only observed: %q", logs.String())
	}
	// Both store paths must be excluded, and each needs one of the two flags to
	// arrive unencoded: under git's default core.quotePath the non-ASCII name
	// comes back as `"tickets/proj/ticket-\303\274ber-7cd2.md"`, and without `-z`
	// the control-character name is C-quoted the same way whatever core.quotePath
	// says. Either quoted form starts with `"` and fails the prefix test, so the
	// path is reported as being outside the store — where checkUnmergedPaths is
	// already blocking on it.
	if contains(logs.String(), "tickets/") {
		t.Errorf("log reports a path inside the store: %q", logs.String())
	}
}

func TestLogForeignUnmergedPathsCapsList(t *testing.T) {
	dir := setupGitRepo(t)

	os.WriteFile(filepath.Join(dir, "blob-a"), []byte("ours\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "blob-b"), []byte("theirs\n"), 0o644)
	oursSHA, _ := execCommand("git", "-C", dir, "hash-object", "-w", "blob-a")
	theirsSHA, _ := execCommand("git", "-C", dir, "hash-object", "-w", "blob-b")

	idx := ""
	for i := 1; i <= maxForeignUnmergedPaths+2; i++ {
		p := fmt.Sprintf("outside-%02d.md", i)
		idx += "100644 " + trimNL(oursSHA) + " 2\t" + p + "\x00"
		idx += "100644 " + trimNL(theirsSHA) + " 3\t" + p + "\x00"
	}
	cmd := exec.Command("git", "-C", dir, "update-index", "-z", "--index-info")
	cmd.Stdin = strings.NewReader(idx)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v (%s)", err, string(out))
	}

	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	logForeignUnmergedPaths(dir)

	if !contains(logs.String(), "outside-01.md") {
		t.Errorf("log drops the first conflicted path: %q", logs.String())
	}
	if contains(logs.String(), "outside-12.md") {
		t.Errorf("log carries every path rather than a bounded list: %q", logs.String())
	}
	if !contains(logs.String(), "+2 more") {
		t.Errorf("log does not report how many paths it left out: %q", logs.String())
	}
}

func TestSyncNestedStoreDetectsConflictMarkers(t *testing.T) {
	parent, storeRoot, _ := nestedStore(t)

	// `diff.relative` is the user's to set, and under it the staged names come
	// back store-relative rather than toplevel-relative, which is not what
	// `git show :<path>` resolves — the scan must pin it off.
	runGit(t, parent, "config", "diff.relative", "true")

	corrupt := []byte(`projects:
    loom:
        store: central
<<<<<<< Updated upstream
        registered_at: "2026-04-25T20:38:12Z"
=======
        registered_at: "2026-04-25T20:38:35Z"
>>>>>>> Stashed changes
`)
	os.WriteFile(filepath.Join(storeRoot, "config.yaml"), corrupt, 0o644)

	before, _ := execCommand("git", "-C", parent, "rev-list", "--count", "HEAD")

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync blocked") || !contains(warning, "conflict marker") {
		t.Fatalf("expected conflict-marker block, got %q", warning)
	}

	after, _ := execCommand("git", "-C", parent, "rev-list", "--count", "HEAD")
	if before != after {
		t.Errorf("commit was created with conflict markers (before=%s after=%s)", before, after)
	}

	// The marker is a machine-local tk artifact and belongs in the store root,
	// not in the enclosing repo's worktree root.
	if blocked := readSyncBlocked(storeRoot); blocked == "" {
		t.Error("expected .tk-sync-blocked marker in the store root")
	}
	if blocked := readSyncBlocked(parent); blocked != "" {
		t.Errorf("marker written to the enclosing repo root: %q", blocked)
	}

	staged, _ := execCommand("git", "-C", parent, "diff", "--cached", "--name-only")
	if contains(staged, "store/config.yaml") {
		t.Errorf("store config.yaml left staged after refusal: %q", staged)
	}
	if !contains(staged, "staged.txt") {
		t.Errorf("refusal unstaged the enclosing repo's work, index = %q", staged)
	}
}

func TestSyncNestedStoreRespectsRebaseInProgress(t *testing.T) {
	parent, storeRoot, _ := nestedStore(t)

	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)
	writeSyncBlocked(storeRoot, "sync blocked: test conflict")
	// The rebase state lives in the enclosing repo's git dir — the store root
	// has no .git of its own.
	os.MkdirAll(filepath.Join(parent, ".git", "rebase-merge"), 0o755)

	before, _ := execCommand("git", "-C", parent, "rev-list", "--count", "HEAD")

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync blocked") {
		t.Fatalf("expected sync to stay blocked mid-rebase, got %q", warning)
	}

	after, _ := execCommand("git", "-C", parent, "rev-list", "--count", "HEAD")
	if before != after {
		t.Errorf("commit was created mid-rebase (before=%s after=%s)", before, after)
	}
}

// pauseRebase leaves repo mid-rebase the way `edit` or `break` does: detached
// HEAD, a rebase-merge directory, a clean working tree and no unmerged paths.
// `--exec false` gets there without an interactive editor.
func pauseRebase(t *testing.T, repo string) {
	t.Helper()
	if err := exec.Command("git", "-C", repo, "rebase", "--exec", "false", "HEAD~1").Run(); err == nil {
		t.Fatal("git rebase --exec false: expected the exec to fail and stop the rebase")
	}
	gitDir, _ := execCommand("git", "-C", repo, "rev-parse", "--absolute-git-dir")
	if _, err := os.Stat(filepath.Join(trimNL(gitDir), "rebase-merge")); err != nil {
		t.Fatalf("expected a paused rebase: %v", err)
	}
}

func TestSyncRefusesWhileEnclosingRepoMidRebase(t *testing.T) {
	parent, storeRoot, _ := nestedStore(t)

	// Start from a clean enclosing worktree — rebase refuses otherwise.
	runGit(t, parent, "reset", "--hard", "HEAD")
	os.Remove(filepath.Join(parent, "untracked.txt"))
	pauseRebase(t, parent)

	// Work the owner does during the pause, which `git rebase --abort` throws
	// away along with the rebase itself.
	os.WriteFile(filepath.Join(parent, "owner-work.txt"), []byte("in flight\n"), 0o644)
	runGit(t, parent, "add", "--", "owner-work.txt")
	runGit(t, parent, "commit", "-m", "owner work during rebase")
	ownerHead, _ := execCommand("git", "-C", parent, "rev-parse", "HEAD")

	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync blocked") || !contains(warning, "a rebase is in progress") {
		t.Fatalf("expected a rebase block, got %q", warning)
	}

	gitDir, _ := execCommand("git", "-C", storeRoot, "rev-parse", "--absolute-git-dir")
	if _, err := os.Stat(filepath.Join(trimNL(gitDir), "rebase-merge")); err != nil {
		t.Errorf("sync destroyed the enclosing repo's in-progress rebase: %v", err)
	}
	if head, _ := execCommand("git", "-C", parent, "rev-parse", "HEAD"); trimNL(head) != trimNL(ownerHead) {
		t.Errorf("HEAD = %q, want the owner's in-rebase commit %q", trimNL(head), trimNL(ownerHead))
	}
	logOut, _ := execCommand("git", "-C", parent, "log", "--oneline", "-1")
	if contains(logOut, "tk: sync tickets") {
		t.Errorf("sync committed onto the rebase's detached HEAD: %q", logOut)
	}
	if blocked := readSyncBlocked(storeRoot); blocked == "" {
		t.Error("expected .tk-sync-blocked marker in the store root")
	}
}

func TestSyncRefusesWhileEnclosingRepoMidMerge(t *testing.T) {
	parent, storeRoot, _ := nestedStore(t)

	runGit(t, parent, "reset", "--hard", "HEAD")
	os.Remove(filepath.Join(parent, "untracked.txt"))
	runGit(t, parent, "checkout", "-b", "side")
	os.WriteFile(filepath.Join(parent, "tracked.txt"), []byte("side\n"), 0o644)
	runGit(t, parent, "commit", "-am", "side change")
	runGit(t, parent, "checkout", "-")
	os.WriteFile(filepath.Join(parent, "tracked.txt"), []byte("main\n"), 0o644)
	runGit(t, parent, "commit", "-am", "main change")
	if err := exec.Command("git", "-C", parent, "merge", "side").Run(); err == nil {
		t.Fatal("expected the merge to conflict")
	}

	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)

	// The conflict is outside centralStorePaths, so the scoped unmerged-paths
	// check does not see it; without the pre-flight guard sync reached the
	// commit and got git's raw "cannot do a partial commit during a merge"
	// every cycle, with no marker.
	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync blocked") || !contains(warning, "a merge is in progress") {
		t.Fatalf("expected a merge block, got %q", warning)
	}
	if blocked := readSyncBlocked(storeRoot); blocked == "" {
		t.Error("expected .tk-sync-blocked marker in the store root")
	}
}

func TestSyncRefusesWhileEnclosingRepoMidRevert(t *testing.T) {
	parent, storeRoot, _ := nestedStore(t)

	runGit(t, parent, "reset", "--hard", "HEAD")
	os.Remove(filepath.Join(parent, "untracked.txt"))
	os.WriteFile(filepath.Join(parent, "tracked.txt"), []byte("v2\n"), 0o644)
	runGit(t, parent, "commit", "-am", "v2")
	os.WriteFile(filepath.Join(parent, "tracked.txt"), []byte("v3\n"), 0o644)
	runGit(t, parent, "commit", "-am", "v3")
	if err := exec.Command("git", "-C", parent, "revert", "--no-edit", "HEAD~1").Run(); err == nil {
		t.Fatal("expected the revert to conflict")
	}

	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)

	before, _ := execCommand("git", "-C", parent, "rev-list", "--count", "HEAD")

	// Unlike a merge, git does not refuse a partial commit during a revert —
	// determine_whence keys only on MERGE_HEAD, CHERRY_PICK_HEAD and the rebase
	// directories — and the conflict is outside centralStorePaths, so the scoped
	// unmerged-paths check cannot see it either. Only the pre-flight guard stops
	// sync committing onto the mid-revert index.
	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync blocked") || !contains(warning, "a revert is in progress") {
		t.Fatalf("expected a revert block, got %q", warning)
	}
	after, _ := execCommand("git", "-C", parent, "rev-list", "--count", "HEAD")
	if before != after {
		t.Errorf("commit was created mid-revert (before=%s after=%s)", before, after)
	}
	if blocked := readSyncBlocked(storeRoot); blocked == "" {
		t.Error("expected .tk-sync-blocked marker in the store root")
	}
}

func TestRepoStateInProgressSequencer(t *testing.T) {
	dir := setupGitRepo(t)

	// The sequencer directory is what a multi-commit `git cherry-pick <range>`
	// or `git revert <range>` leaves behind, and it outlives the per-commit
	// CHERRY_PICK_HEAD / REVERT_HEAD within a sequence.
	os.MkdirAll(filepath.Join(dir, ".git", "sequencer"), 0o755)

	state, known := repoStateInProgress(dir)
	if !known || state != stateSequence {
		t.Errorf("repoStateInProgress = (%q, %v), want (%q, true)", state, known, stateSequence)
	}
}

func TestSyncBlocksWhenConflictMarkerScanCannotRun(t *testing.T) {
	dir := setupGitRepo(t)

	os.MkdirAll(filepath.Join(dir, "tickets", "proj"), 0o755)
	os.WriteFile(filepath.Join(dir, "tickets", "proj", "clean.md"), []byte("---\ntitle: Clean\n---\n"), 0o644)

	// Break the scan's own `git diff` while everything around it still works —
	// the shape of running against a git older than the 2.28 that introduced
	// `--no-relative`. Failing open would drop the guard silently every cycle
	// and push conflict-markered content on to every other machine.
	runGit(t, dir, "config", "diff.orderfile", filepath.Join(dir, "no-such-orderfile"))

	before, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")

	warning := syncCentralStore(context.Background(), dir)
	if !contains(warning, "sync blocked") || !contains(warning, "cannot list") {
		t.Fatalf("expected the unrunnable scan to block, got %q", warning)
	}

	after, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")
	if before != after {
		t.Errorf("commit was created with the marker scan unrunnable (before=%s after=%s)", before, after)
	}
	if blocked := readSyncBlocked(dir); blocked == "" {
		t.Error("expected .tk-sync-blocked marker to be written")
	}
}

func TestSyncSanitizesTicketFilenameInWarning(t *testing.T) {
	dir := setupGitRepo(t)

	// git permits newlines in a path and `-z` hands the name over raw, so a
	// ticket file pushed from another machine can forge lines in the message
	// `tk status` prints and `tk serve` writes to its log.
	name := "ticket-\nsync status:   ok\n-7cd2.md"
	os.MkdirAll(filepath.Join(dir, "tickets", "proj"), 0o755)
	corrupt := []byte("---\ntitle: Forged\n---\n<<<<<<< Updated upstream\nours\n=======\ntheirs\n>>>>>>> Stashed changes\n")
	os.WriteFile(filepath.Join(dir, "tickets", "proj", name), corrupt, 0o644)

	warning := syncCentralStore(context.Background(), dir)
	if !contains(warning, "sync blocked") || !contains(warning, "conflict marker") {
		t.Fatalf("expected conflict-marker block, got %q", warning)
	}
	if strings.ContainsAny(warning, "\n\r") {
		t.Errorf("warning carries the filename's line breaks verbatim: %q", warning)
	}
	if !contains(warning, "�") {
		t.Errorf("warning does not replace the filename's control characters: %q", warning)
	}
	// The marker is what `tk status` reads back, so it must be sanitized too.
	if blocked := readSyncBlocked(dir); strings.ContainsAny(blocked, "\n\r") {
		t.Errorf("blocked marker carries the filename's line breaks: %q", blocked)
	}
}

func TestRebaseInProgress(t *testing.T) {
	dir := setupGitRepo(t)
	os.WriteFile(filepath.Join(dir, "second.txt"), []byte("second\n"), 0o644)
	runGit(t, dir, "add", "-A")
	runGit(t, dir, "commit", "-m", "second")

	if rebaseInProgress(dir) {
		t.Error("clean repo reported as mid-rebase")
	}

	pauseRebase(t, dir)
	if !rebaseInProgress(dir) {
		t.Error("paused rebase not reported")
	}

	// Unknown state counts as in progress: an abort that should not have run
	// destroys work, one that is skipped leaves a rebase to finish.
	if !rebaseInProgress(t.TempDir()) {
		t.Error("a directory git cannot answer for should count as mid-rebase")
	}
}

func TestSyncDetectsConflictMarkersInNonASCIIFilename(t *testing.T) {
	dir := setupGitRepo(t)

	// slugifyTitle keeps Unicode letters, so tk writes such names itself. Under
	// git's default core.quotePath the staged name comes back octal-escaped and
	// quoted, which no `git show` resolves.
	name := "ticket-über-größe-7cd2.md"
	os.MkdirAll(filepath.Join(dir, "tickets", "proj"), 0o755)
	corrupt := []byte("---\ntitle: Über\n---\n<<<<<<< Updated upstream\nours\n=======\ntheirs\n>>>>>>> Stashed changes\n")
	os.WriteFile(filepath.Join(dir, "tickets", "proj", name), corrupt, 0o644)

	before, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")

	warning := syncCentralStore(context.Background(), dir)
	if !contains(warning, "sync blocked") || !contains(warning, "conflict marker") {
		t.Fatalf("expected conflict-marker block, got %q", warning)
	}
	if !contains(warning, name) {
		t.Errorf("warning does not name the ticket: %q", warning)
	}

	after, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")
	if before != after {
		t.Errorf("commit was created with conflict markers (before=%s after=%s)", before, after)
	}
}

func TestSyncWarnsWhenStoreIsGitignored(t *testing.T) {
	parent, storeRoot, _ := nestedStore(t)

	// The store root ignored by the enclosing repo: `git add -- tickets/` exits
	// non-zero, and a swallowed failure leaves sync returning the no-op forever.
	os.WriteFile(filepath.Join(parent, ".gitignore"), []byte("store/\n"), 0o644)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "git add tickets/ failed") {
		t.Fatalf("expected the add failure to surface, got %q", warning)
	}
	// Match init's test and assert on the word rather than git's full English
	// sentence, which wording changes and a translated locale both break.
	if !contains(warning, "ignored") {
		t.Errorf("warning does not carry git's message: %q", warning)
	}
	// A gitignored store root is permanent, not transient: without the marker
	// `tk status` reports ok forever while every cycle fails.
	if blocked := readSyncBlocked(storeRoot); blocked == "" {
		t.Error("expected .tk-sync-blocked marker after the add failure")
	}
	// git's ignored-path output runs to several lines and names paths from the
	// repository, so it is filtered like every other output reaching the marker.
	if strings.ContainsAny(warning, "\n\r") {
		t.Errorf("git's multi-line add output reaches the warning intact: %q", warning)
	}
	if blocked := readSyncBlocked(storeRoot); strings.ContainsAny(blocked, "\n\r") {
		t.Errorf("marker carries the add output's line breaks: %q", blocked)
	}
}

func TestSyncAutoPull(t *testing.T) {
	// Bare remote
	bare := t.TempDir()
	runGit(t, bare, "init", "--bare")

	// Repo A — the syncing repo, no local changes
	repoA := setupGitRepo(t)
	runGit(t, repoA, "remote", "add", "origin", bare)
	runGit(t, repoA, "push", "-u", "origin", "HEAD")

	// Repo B — another writer pushes a commit
	repoB := t.TempDir()
	exec.Command("git", "clone", bare, repoB).Run()
	exec.Command("git", "-C", repoB, "config", "user.email", "other@test.com").Run()
	exec.Command("git", "-C", repoB, "config", "user.name", "other").Run()
	os.MkdirAll(filepath.Join(repoB, "tickets"), 0o755)
	os.WriteFile(filepath.Join(repoB, "tickets", "from-b.md"), []byte("---\ntitle: From B\n---\n"), 0o644)
	exec.Command("git", "-C", repoB, "add", "-A").Run()
	exec.Command("git", "-C", repoB, "commit", "-m", "from B").Run()
	exec.Command("git", "-C", repoB, "push").Run()

	// Sync from A with no local changes — should pull B's commit
	warning := syncCentralStore(context.Background(), repoA)
	if warning != "" {
		t.Fatalf("syncCentralStore returned warning: %s", warning)
	}

	if _, err := os.Stat(filepath.Join(repoA, "tickets", "from-b.md")); err != nil {
		t.Errorf("expected from-b.md to be pulled into repoA, got %v", err)
	}
}

// syncedStore is a store root that is its own repository with a bare upstream,
// holding one committed and pushed ticket, so a cycle has a remote to fetch
// from and something behind it to merge.
func syncedStore(t *testing.T) (storeRoot, bare string) {
	t.Helper()
	bare = t.TempDir()
	runGit(t, bare, "init", "--bare")
	storeRoot = setupGitRepo(t)
	os.MkdirAll(filepath.Join(storeRoot, "tickets", "proj"), 0o755)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "seed.md"), ticketFile("seed", "Seed", ""), 0o644)
	runGit(t, storeRoot, "add", "-A")
	runGit(t, storeRoot, "commit", "-m", "seed")
	runGit(t, storeRoot, "remote", "add", "origin", bare)
	runGit(t, storeRoot, "push", "-u", "origin", "HEAD")
	return storeRoot, bare
}

// The fetch is the network half and runs outside the store lock; the rebase
// pull and the commit are the tree half and wait for it. Holding the lock
// exclusively from another goroutine, the cycle's fetch is observed landing in
// the remote-tracking ref while nothing in the working tree has moved, and
// the pull and the commit land only once the hold is released.
func TestSyncFetchesOutsideTheStoreLockAndAppliesTheTreeUnderIt(t *testing.T) {
	storeRoot, bare := syncedStore(t)
	pushFromOtherClone(t, bare, "tickets/proj/other.md", string(ticketFile("other", "Other", "")))
	remoteHead, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "local.md"), ticketFile("local", "Local", ""), 0o644)
	before, _ := execCommand("git", "-C", storeRoot, "rev-parse", "HEAD")

	held := make(chan struct{})
	release := make(chan struct{})
	holder := make(chan error, 1)
	go func() {
		holder <- ticket.WithStoreLock(storeRoot, true, func() error {
			close(held)
			<-release
			return nil
		})
	}()
	<-held

	result := make(chan string, 1)
	go func() { result <- syncCentralStore(context.Background(), storeRoot) }()

	deadline := time.Now().Add(10 * time.Second)
	for {
		if upstream, _ := execCommand("git", "-C", storeRoot, "rev-parse", "@{u}"); trimNL(upstream) == trimNL(remoteHead) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the cycle's fetch did not land while the store lock was held")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Fetched, and blocked on the lock: nothing has touched the tree.
	if head, _ := execCommand("git", "-C", storeRoot, "rev-parse", "HEAD"); head != before {
		t.Errorf("HEAD moved to %s while the store lock was held elsewhere", head)
	}
	if _, err := os.Stat(filepath.Join(storeRoot, "tickets", "proj", "other.md")); err == nil {
		t.Error("the rebase pull ran while the store lock was held elsewhere")
	}
	select {
	case warning := <-result:
		t.Fatalf("cycle finished while the store lock was held elsewhere: %q", warning)
	default:
	}

	close(release)
	if err := <-holder; err != nil {
		t.Fatalf("WithStoreLock: %v", err)
	}
	var warning string
	select {
	case warning = <-result:
	case <-time.After(10 * time.Second):
		t.Fatal("cycle did not finish after the store lock was released")
	}
	if warning != "" {
		t.Fatalf("syncCentralStore returned warning: %s", warning)
	}
	if _, err := os.Stat(filepath.Join(storeRoot, "tickets", "proj", "other.md")); err != nil {
		t.Errorf("other.md not pulled after the lock was released: %v", err)
	}
	if logOut, _ := execCommand("git", "-C", bare, "log", "--oneline", "-1"); !contains(logOut, "tk: sync tickets") {
		t.Errorf("bare repo HEAD = %q, want the sync commit", logOut)
	}
}

// A lock that cannot be taken skips the cycle with a warning and no marker: a
// stuck writer is transient, and a marker would hold `tk status` at blocked
// over it. The lock directory is made unusable here, the one cause that
// surfaces without waiting out the lock's timeout.
func TestSyncSkipsTheCycleWhenTheStoreLockIsUnusable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	os.MkdirAll(filepath.Join(cache, "tk"), 0o755)
	os.WriteFile(filepath.Join(cache, "tk", "locks"), []byte("not a directory\n"), 0o644)

	dir := setupGitRepo(t)
	os.MkdirAll(filepath.Join(dir, "tickets", "proj"), 0o755)
	os.WriteFile(filepath.Join(dir, "tickets", "proj", "local.md"), ticketFile("local", "Local", ""), 0o644)
	before, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")

	warning := syncCentralStore(context.Background(), dir)
	if !contains(warning, "sync skipped: store lock:") {
		t.Fatalf("expected the skipped cycle, got %q", warning)
	}
	if blocked := readSyncBlocked(dir); blocked != "" {
		t.Errorf("a skipped cycle wrote the blocked marker: %q", blocked)
	}
	if after, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD"); after != before {
		t.Errorf("a skipped cycle committed (before=%s after=%s)", before, after)
	}
}

// A merge that brings in a leaf whose parent does not exist is reported, and
// the cycle still commits and pushes: git has nothing to resolve, and the
// snapshot already keeps the leaf out of the frontier. The report is for the
// cycle that merged it — the next one, with nothing new to merge, is quiet.
func TestSyncReportsInvalidGraphStateAMergeBroughtIn(t *testing.T) {
	storeRoot, bare := syncedStore(t)
	pushFromOtherClone(t, bare, "tickets/proj/orphan.md", string(ticketFile("orphan", "Orphan", "nope-1234")))
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "local.md"), ticketFile("local", "Local", ""), 0o644)

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync: merged store has 0 diagnostic(s) and 1 invalid relationship(s)") {
		t.Fatalf("expected the merged-store report, got %q", warning)
	}
	if !contains(warning, "run tk audit") || !contains(warning, "parent proj/nope-1234 does not resolve") {
		t.Errorf("report does not name the remedy and the cause: %q", warning)
	}
	if blocked := readSyncBlocked(storeRoot); blocked != "" {
		t.Errorf("a report wrote the blocked marker: %q", blocked)
	}
	if logOut, _ := execCommand("git", "-C", bare, "log", "--oneline", "-1"); !contains(logOut, "tk: sync tickets") {
		t.Errorf("bare repo HEAD = %q, want the sync commit landed despite the report", logOut)
	}
	if _, err := os.Stat(filepath.Join(storeRoot, "tickets", "proj", "orphan.md")); err != nil {
		t.Errorf("orphan.md not merged: %v", err)
	}

	if again := syncCentralStore(context.Background(), storeRoot); again != "" {
		t.Errorf("second cycle = %q, want the report not repeated over an unchanged tree", again)
	}
}

// A merge followed by a commit the guards block reports both: the block is
// what stopped the cycle, and the merged store's invalid state is already in
// the tree whether or not the commit landed.
func TestSyncReportsMergedStoreStateBesideABlockedCommit(t *testing.T) {
	storeRoot, bare := syncedStore(t)
	pushFromOtherClone(t, bare, "tickets/proj/orphan.md", string(ticketFile("orphan", "Orphan", "nope-1234")))
	conflicted := string(ticketFile("local", "Local", "")) + "\n<<<<<<< HEAD\nours\n=======\ntheirs\n>>>>>>> theirs\n"
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "local.md"), []byte(conflicted), 0o644)

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync blocked") || !contains(warning, "conflict marker") {
		t.Fatalf("expected the blocked commit, got %q", warning)
	}
	if !contains(warning, "sync: merged store has") || !contains(warning, "parent proj/nope-1234 does not resolve") {
		t.Errorf("blocked cycle dropped the merged-store report: %q", warning)
	}
}

func TestSyncRefusesConflictMarkers(t *testing.T) {
	dir := setupGitRepo(t)

	// Drop a config.yaml containing unresolved git conflict markers, the
	// exact failure we shipped in 7.2 when autostash pop collided on
	// registered_at.
	corrupt := []byte(`projects:
    loom:
        store: central
<<<<<<< Updated upstream
        registered_at: "2026-04-25T20:38:12Z"
=======
        registered_at: "2026-04-25T20:38:35Z"
>>>>>>> Stashed changes
`)
	os.WriteFile(filepath.Join(dir, "config.yaml"), corrupt, 0o644)

	before, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")

	warning := syncCentralStore(context.Background(), dir)
	if !contains(warning, "sync blocked") || !contains(warning, "conflict marker") {
		t.Fatalf("expected conflict-marker block, got %q", warning)
	}

	after, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")
	if before != after {
		t.Errorf("commit was created with conflict markers (before=%s after=%s)", before, after)
	}

	if blocked := readSyncBlocked(dir); blocked == "" {
		t.Error("expected .tk-sync-blocked marker to be written")
	}

	// Index must not retain the bad blob.
	staged, _ := execCommand("git", "-C", dir, "diff", "--cached", "--name-only")
	if contains(staged, "config.yaml") {
		t.Errorf("config.yaml left staged after refusal: %q", staged)
	}
}

func TestSyncRefusesUnmergedPaths(t *testing.T) {
	dir := setupGitRepo(t)

	// Synthesize an unmerged index entry by writing the same path at
	// stages 2 and 3 with different blobs. This is what `git ls-files -u`
	// reports after an autostash pop conflict, even though no rebase
	// directory exists.
	os.WriteFile(filepath.Join(dir, "ours.txt"), []byte("ours\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "theirs.txt"), []byte("theirs\n"), 0o644)
	oursSHA, _ := execCommand("git", "-C", dir, "hash-object", "-w", "ours.txt")
	theirsSHA, _ := execCommand("git", "-C", dir, "hash-object", "-w", "theirs.txt")
	oursSHA = trimNL(oursSHA)
	theirsSHA = trimNL(theirsSHA)

	exec.Command("git", "-C", dir, "rm", "--cached", "-f", "ours.txt").Run()
	exec.Command("git", "-C", dir, "rm", "--cached", "-f", "theirs.txt").Run()

	idx := "100644 " + oursSHA + " 2\tconfig.yaml\n100644 " + theirsSHA + " 3\tconfig.yaml\n"
	cmd := exec.Command("git", "-C", dir, "update-index", "--index-info")
	cmd.Stdin = strings.NewReader(idx)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("update-index: %v (%s)", err, string(out))
	}

	before, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")

	warning := syncCentralStore(context.Background(), dir)
	if !contains(warning, "sync blocked") || !contains(warning, "unmerged") {
		t.Fatalf("expected unmerged-paths block, got %q", warning)
	}

	after, _ := execCommand("git", "-C", dir, "rev-list", "--count", "HEAD")
	if before != after {
		t.Errorf("commit was created with unmerged paths (before=%s after=%s)", before, after)
	}

	if blocked := readSyncBlocked(dir); blocked == "" {
		t.Error("expected .tk-sync-blocked marker to be written")
	}
}

func trimNL(s string) string { return strings.TrimSpace(s) }

func TestSyncBlocked(t *testing.T) {
	dir := setupGitRepo(t)

	// Write a sync-blocked marker and simulate active rebase
	writeSyncBlocked(dir, "sync blocked: test conflict")
	rebaseDir := filepath.Join(dir, ".git", "rebase-merge")
	os.MkdirAll(rebaseDir, 0o755)

	// Sync should skip and return the blocked message
	warning := syncCentralStore(context.Background(), dir)
	if !contains(warning, "sync blocked") {
		t.Errorf("expected blocked warning, got %q", warning)
	}

	// Remove rebase dir (simulate conflict resolution) and the marker
	os.RemoveAll(rebaseDir)
	// syncCentralStore should now clear the block and proceed

	os.MkdirAll(filepath.Join(dir, "tickets"), 0o755)
	os.WriteFile(filepath.Join(dir, "tickets", "unblocked.md"), []byte("---\ntitle: Unblocked\n---\n"), 0o644)
	warning = syncCentralStore(context.Background(), dir)
	if warning != "" {
		t.Fatalf("sync after resolution returned warning: %s", warning)
	}

	// Verify the blocked marker was cleared
	if blocked := readSyncBlocked(dir); blocked != "" {
		t.Errorf("sync-blocked marker should be cleared, got %q", blocked)
	}
}

// A store whose branch has a remote but no upstream cannot push its ticket
// commits, and says so on every cycle — the one that committed and every idle
// one after it — rather than reporting a clean sync once the commit is made,
// so the last success stays where it was.
func TestSyncWithoutUpstreamKeepsReportingFailure(t *testing.T) {
	storeRoot, bare := syncedStore(t)
	maintainedStudio(t, storeRoot, checkout(t, "proj"), "1h")
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	m, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(m.release)
	m.tick(context.Background())
	succeeded := m.Status().Sync.LastSuccess
	if st := m.Status().Sync; st.LastError != "" || succeeded == nil {
		t.Fatalf("sync before the upstream went = %+v, want a clean cycle", st)
	}
	remoteHead, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD")

	runGit(t, storeRoot, "branch", "--unset-upstream")
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "edit.md"), ticketFile("edit", "Edit", ""), 0o644)
	for cycle := 1; cycle <= 2; cycle++ {
		m.tick(context.Background())
		st := m.Status().Sync
		if !contains(st.LastError, "upstream") {
			t.Errorf("cycle %d: last_error = %q, want the missing upstream reported", cycle, st.LastError)
		}
		if st.LastSuccess == nil || !st.LastSuccess.Equal(*succeeded) {
			t.Errorf("cycle %d: last_success = %v, want it kept at %s", cycle, st.LastSuccess, succeeded)
		}
	}
	if head, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD"); head != remoteHead {
		t.Errorf("the remote moved from %s to %s with no upstream to push to", trimNL(remoteHead), trimNL(head))
	}
}

// A cycle that commits nothing retries only the ticket commits a failed push
// left behind. In a store nested in someone else's repo, the owner's own
// commit ahead of the upstream is theirs to publish, and the cycle leaves the
// remote as it was — with no ticket commit outstanding, and with one the
// owner's commits would go out beside.
func TestSyncIdleCycleLeavesOwnerCommitsUnpushed(t *testing.T) {
	parent, storeRoot, bare := nestedStore(t)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)
	if warning := syncCentralStore(context.Background(), storeRoot); warning != "" {
		t.Fatalf("first sync: %s", warning)
	}
	runGit(t, parent, "commit", "-q", "-m", "owner work in progress")
	remoteHead, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD")

	if warning := syncCentralStore(context.Background(), storeRoot); warning != "" {
		t.Fatalf("idle sync: %s", warning)
	}
	if head, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD"); head != remoteHead {
		t.Errorf("an idle cycle pushed the owner's commit: the remote moved from %s to %s", trimNL(remoteHead), trimNL(head))
	}
	if ahead, _ := execCommand("git", "-C", parent, "rev-list", "--count", "@{u}..HEAD"); trimNL(ahead) != "1" {
		t.Errorf("the owner's branch is %s ahead of its upstream, want its one commit", trimNL(ahead))
	}

	// A ticket commit a rejected push left behind, then more owner work: the
	// retry would publish the owner's commits with it, so it waits and the
	// status says the sync is pending.
	t.Setenv("HOME", t.TempDir())
	log.SetOutput(io.Discard)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	hook := filepath.Join(bare, "hooks", "pre-receive")
	if err := os.WriteFile(hook, []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "outstanding.md"), []byte("---\ntitle: Outstanding\n---\n"), 0o644)
	if warning := syncCentralStore(context.Background(), storeRoot); warning == "" {
		t.Fatal("a push through a rejecting hook reported a clean sync")
	}
	if err := os.Remove(hook); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(parent, "later.txt"), []byte("later\n"), 0o644)
	runGit(t, parent, "add", "--", "later.txt")
	runGit(t, parent, "commit", "-q", "-m", "more owner work")

	m, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	if !m.acquire() {
		t.Fatal("maintenance lock not taken")
	}
	t.Cleanup(m.release)
	m.syncCycle(context.Background(), storeRoot)
	if st := m.Status().Sync; !contains(st.LastError, "sync pending") || !contains(st.LastError, "outside the store") {
		t.Errorf("status with a ticket commit behind owner commits = %+v, want the sync reported pending", st)
	}
	if head, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD"); head != remoteHead {
		t.Errorf("an idle cycle pushed the owner's commits with the ticket commit: the remote moved from %s to %s", trimNL(remoteHead), trimNL(head))
	}

	// The next ticket edit commits, and its push would carry the owner's
	// commits just the same, so it waits too.
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "next.md"), []byte("---\ntitle: Next\n---\n"), 0o644)
	m.syncCycle(context.Background(), storeRoot)
	if subject, _ := execCommand("git", "-C", parent, "log", "-1", "--format=%s", "--", "store/tickets/proj/next.md"); trimNL(subject) != "tk: sync tickets" {
		t.Fatalf("the ticket edit was not committed: last commit touching it = %q", trimNL(subject))
	}
	if st := m.Status().Sync; !contains(st.LastError, "sync pending") || !contains(st.LastError, "outside the store") {
		t.Errorf("status after a ticket edit committed behind owner commits = %+v, want the sync reported pending", st)
	}
	if head, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD"); head != remoteHead {
		t.Errorf("a cycle that committed a ticket edit pushed the owner's commits with it: the remote moved from %s to %s", trimNL(remoteHead), trimNL(head))
	}
}

// A topic branch that added a scratch file and then removed it, merged into
// the enclosing repo's branch, leaves no net change outside the store, and
// git's default history simplification walks past the merge. Its commits are
// still the owner's, carrying the file, so the ticket edit's push waits.
func TestSyncNestedStoreHoldsAMergedBranchWhoseChangesCancelOut(t *testing.T) {
	parent, storeRoot, bare := nestedStore(t)
	remoteHead, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD")

	topic := filepath.Join(t.TempDir(), "topic")
	runGit(t, parent, "worktree", "add", "-q", "-b", "topic", topic)
	os.WriteFile(filepath.Join(topic, "scratch.txt"), []byte("private\n"), 0o644)
	runGit(t, topic, "add", "--", "scratch.txt")
	runGit(t, topic, "commit", "-q", "-m", "add scratch")
	runGit(t, topic, "rm", "-q", "--", "scratch.txt")
	runGit(t, topic, "commit", "-q", "-m", "remove scratch")
	// The merge is built with plumbing so the enclosing repo's work in flight
	// stays where it is; its tree is HEAD's, which is what the merge leaves.
	merge, _ := execCommand("git", "-C", parent, "commit-tree", "HEAD^{tree}", "-p", "HEAD", "-p", "topic", "-m", "merge topic")
	runGit(t, parent, "update-ref", "HEAD", trimNL(merge))

	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "nested.md"), []byte("---\ntitle: Nested\n---\n"), 0o644)
	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync pending") || !contains(warning, "outside the store") {
		t.Errorf("warning = %q, want the push held for the merged branch's commits", warning)
	}
	if head, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD"); head != remoteHead {
		t.Errorf("the ticket edit's push published the merged branch: the remote moved from %s to %s", trimNL(remoteHead), trimNL(head))
	}
}

// Under push.default=matching a bare git push publishes every branch the
// remote also has. The sync inspects only the current branch, so it pushes
// only that one: another branch ahead of its remote stays where it is.
func TestSyncPushesOnlyTheCurrentBranch(t *testing.T) {
	storeRoot, bare := syncedStore(t)
	runGit(t, storeRoot, "config", "push.default", "matching")
	runGit(t, storeRoot, "push", "-q", "origin", "HEAD:refs/heads/other")
	other := filepath.Join(t.TempDir(), "other")
	runGit(t, storeRoot, "worktree", "add", "-q", "-b", "other", other, "origin/other")
	os.WriteFile(filepath.Join(other, "wip.txt"), []byte("work in progress\n"), 0o644)
	runGit(t, other, "add", "--", "wip.txt")
	runGit(t, other, "commit", "-q", "-m", "work in progress")
	remoteOther, _ := execCommand("git", "-C", bare, "rev-parse", "refs/heads/other")

	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "edit.md"), ticketFile("edit", "Edit", ""), 0o644)
	if warning := syncCentralStore(context.Background(), storeRoot); warning != "" {
		t.Fatalf("syncCentralStore returned warning: %s", warning)
	}
	if logOut, _ := execCommand("git", "-C", storeRoot, "log", "--oneline", "-1", "@{u}"); !contains(logOut, "tk: sync tickets") {
		t.Errorf("upstream HEAD = %q, want the sync commit pushed", logOut)
	}
	if now, _ := execCommand("git", "-C", bare, "rev-parse", "refs/heads/other"); now != remoteOther {
		t.Errorf("sync pushed another branch: the remote's other moved from %s to %s", trimNL(remoteOther), trimNL(now))
	}
}

// A commit made while the first push waits on the remote is not in the
// history that push inspected. The pre-receive hook makes one outside the
// store, then rejects the push; the retry's rebase carries it onto the tip, so
// the retry inspects that tip again and holds rather than publish it.
func TestSyncRetryDoesNotPublishACommitMadeDuringThePush(t *testing.T) {
	storeRoot, bare := syncedStore(t)
	remoteHead, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD")
	flag := filepath.Join(t.TempDir(), "rejected")
	hook := fmt.Sprintf(`#!/bin/sh
[ -f '%s' ] && exit 0
touch '%s'
unset GIT_DIR GIT_OBJECT_DIRECTORY GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_QUARANTINE_PATH
cd '%s' || exit 1
echo private > private.txt
git add -- private.txt
git commit -q -m private -- private.txt
exit 1
`, flag, flag, storeRoot)
	if err := os.WriteFile(filepath.Join(bare, "hooks", "pre-receive"), []byte(hook), 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "edit.md"), ticketFile("edit", "Edit", ""), 0o644)

	warning := syncCentralStore(context.Background(), storeRoot)
	if _, err := os.Stat(flag); err != nil {
		t.Fatalf("the first push never reached the hook: %v", err)
	}
	if subject, _ := execCommand("git", "-C", storeRoot, "log", "-1", "--format=%s"); trimNL(subject) != "private" {
		t.Fatalf("HEAD = %q, want the commit the hook made during the push", trimNL(subject))
	}
	if !contains(warning, "sync pending") || !contains(warning, "1 commit(s) outside the store") {
		t.Errorf("warning = %q, want the retry held for the commit outside the store", warning)
	}
	if head, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD"); head != remoteHead {
		t.Errorf("the retry published the commit made during the push: the remote moved from %s to %s", trimNL(remoteHead), trimNL(head))
	}
}

// An owner working from a fork tracks the shared repository and pushes to
// their fork through remote.pushDefault. Sync inspects the history against
// the upstream it tracks, so it pushes to neither: not to the shared
// repository past the destination the owner chose, and not to the fork.
func TestSyncHoldsABranchThatPushesElsewhere(t *testing.T) {
	storeRoot, bare := syncedStore(t)
	fork := t.TempDir()
	runGit(t, fork, "init", "-q", "--bare")
	runGit(t, storeRoot, "remote", "add", "fork", fork)
	runGit(t, storeRoot, "config", "remote.pushDefault", "fork")
	remoteHead, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD")
	os.WriteFile(filepath.Join(storeRoot, "tickets", "proj", "edit.md"), ticketFile("edit", "Edit", ""), 0o644)

	warning := syncCentralStore(context.Background(), storeRoot)
	if !contains(warning, "sync pending") || !contains(warning, "tracks origin but pushes to fork") {
		t.Errorf("warning = %q, want the sync pending, naming both remotes", warning)
	}
	if subject, _ := execCommand("git", "-C", storeRoot, "log", "-1", "--format=%s"); trimNL(subject) != "tk: sync tickets" {
		t.Errorf("HEAD = %q, want the ticket edit committed", trimNL(subject))
	}
	if head, _ := execCommand("git", "-C", bare, "rev-parse", "HEAD"); head != remoteHead {
		t.Errorf("sync pushed to the tracked remote past the push remote: it moved from %s to %s", trimNL(remoteHead), trimNL(head))
	}
	if refs, _ := execCommand("git", "-C", fork, "for-each-ref"); trimNL(refs) != "" {
		t.Errorf("sync pushed to the fork: it holds %q", refs)
	}
}

func TestServeSyncStarts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// Create a central store with git
	storeRoot := filepath.Join(home, ".tickets")
	os.MkdirAll(storeRoot, 0o755)
	runGit(t, storeRoot, "init")
	runGit(t, storeRoot, "config", "user.email", "test@test.com")
	runGit(t, storeRoot, "config", "user.name", "test")
	os.WriteFile(filepath.Join(storeRoot, ".gitkeep"), []byte(""), 0o644)
	runGit(t, storeRoot, "add", "-A")
	runGit(t, storeRoot, "commit", "-m", "init")

	// Save config with central_root
	cfg := project.Config{CentralRoot: storeRoot, Projects: map[string]project.ProjectConfig{}}
	project.Save(cfg)

	// Verify findGitRoot works — it is the gate serve applies before starting
	// the loop, which then runs against the store root.
	gitRoot, err := findGitRoot(storeRoot)
	if err != nil {
		t.Fatalf("findGitRoot: %v", err)
	}

	// Launch sync loop with short interval, cancel quickly
	ctx, cancel := context.WithCancel(context.Background())

	// Write a file to sync under tickets/
	os.MkdirAll(filepath.Join(storeRoot, "tickets"), 0o755)
	os.WriteFile(filepath.Join(storeRoot, "tickets", "sync-test.md"), []byte("test"), 0o644)

	m, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	go m.run(ctx, 100*time.Millisecond)

	// Wait for at least one cycle
	time.Sleep(300 * time.Millisecond)
	cancel()

	// Join the loop before asserting: cancel only signals, and the loop shells
	// out to git, so a surviving child races both the log read below and
	// t.TempDir()'s RemoveAll of the repo it is writing in.
	select {
	case <-m.done:
	case <-time.After(2 * time.Second):
		t.Fatal("the maintenance loop did not stop after context cancel")
	}

	// Verify the file was committed
	out, _ := execCommand("git", "-C", gitRoot, "log", "--oneline")
	if !contains(out, "tk: sync tickets") {
		t.Errorf("sync loop did not commit, log: %s", out)
	}
}

func TestServeSyncShutdown(t *testing.T) {
	dir := setupGitRepo(t)

	t.Setenv("HOME", t.TempDir())
	if err := project.Save(project.Config{CentralRoot: dir, Projects: map[string]project.ProjectConfig{}}); err != nil {
		t.Fatal(err)
	}
	m, err := newMaintenance()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go m.run(ctx, 50*time.Millisecond)

	// Let it run briefly
	time.Sleep(150 * time.Millisecond)
	cancel()

	// Should stop promptly
	select {
	case <-m.done:
		// good
	case <-time.After(2 * time.Second):
		t.Fatal("the maintenance loop did not stop after context cancel")
	}
}

func TestSyncIntervalConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	// No config — should return default
	d := syncInterval()
	if d != defaultSyncInterval {
		t.Errorf("default interval = %v, want %v", d, defaultSyncInterval)
	}

	// Set custom interval
	cfg := project.Config{SyncInterval: "10s", Projects: map[string]project.ProjectConfig{}}
	project.Save(cfg)

	d = syncInterval()
	if d != 10*time.Second {
		t.Errorf("custom interval = %v, want 10s", d)
	}
}

func TestSyncCommand(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	centralRoot := filepath.Join(home, ".tickets")
	dir := setupGitRepo(t)

	// Set up config pointing to our test repo as central root
	cfg := project.Config{CentralRoot: dir, Projects: map[string]project.ProjectConfig{}}
	project.Save(cfg)
	_ = centralRoot

	// Create a file to sync under tickets/
	os.MkdirAll(filepath.Join(dir, "tickets"), 0o755)
	os.WriteFile(filepath.Join(dir, "tickets", "sync-cmd-test.md"), []byte("test"), 0o644)

	err := runSync(syncCmd, nil)
	if err != nil {
		t.Fatalf("runSync: %v", err)
	}

	// Verify committed
	out, _ := execCommand("git", "-C", dir, "log", "--oneline", "-1")
	if !contains(out, "tk: sync tickets") {
		t.Errorf("expected sync commit, got %q", out)
	}
}

func TestSyncCommandJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	dir := setupGitRepo(t)

	cfg := project.Config{CentralRoot: dir, Projects: map[string]project.ProjectConfig{}}
	project.Save(cfg)

	// Capture stdout
	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	jsonOutput = true
	defer func() { jsonOutput = false }()

	err := runSync(syncCmd, nil)

	w.Close()
	os.Stdout = oldStdout

	if err != nil {
		t.Fatalf("runSync --json: %v", err)
	}

	buf := make([]byte, 4096)
	n, _ := r.Read(buf)
	output := string(buf[:n])

	var result map[string]any
	if err := json.Unmarshal([]byte(output), &result); err != nil {
		t.Fatalf("json parse: %v\noutput: %s", err, output)
	}

	if _, ok := result["synced"]; !ok {
		t.Error("missing 'synced' field")
	}
	if _, ok := result["warning"]; !ok {
		t.Error("missing 'warning' field")
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(s) > 0 && containsStr(s, substr))
}

func containsStr(s, sub string) bool {
	for i := 0; i <= len(s)-len(sub); i++ {
		if s[i:i+len(sub)] == sub {
			return true
		}
	}
	return false
}
