package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/journal"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/spf13/cobra"
)

const (
	defaultSyncInterval = 5 * time.Second
	syncBlockedFile     = ".tk-sync-blocked"
)

// In-progress git operations sync refuses to run a cycle inside. The values are
// interpolated into the blocked-marker message, so they read as noun phrases.
const (
	stateRebase     = "a rebase"
	stateMerge      = "a merge"
	stateCherryPick = "a cherry-pick"
	stateRevert     = "a revert"
	// The sequencer directory backs the multi-commit forms of both cherry-pick
	// and revert, and telling them apart means parsing sequencer/todo. The
	// per-operation entries are checked first, so this only names the state in
	// the window where the current commit's HEAD file is gone but the sequence
	// has not finished — where either is still true.
	stateSequence = "a cherry-pick or revert sequence"
)

// centralStorePaths are the tk-managed paths inside the central store root: the
// tickets directory, the shared config and the namespace catalog. They are the
// only paths init's bootstrap and every sync cycle stage. `git -C` sets the
// working directory but not the pathspec, so staging without one sweeps up the
// entire worktree of a repo the store root happens to be nested inside. Both
// consumers run git with `-C <storeRoot>` and scope staging, the staged-changes
// check and the commit to these same relative paths, so neither can commit
// anything outside the store root.
var centralStorePaths = []string{"tickets/", "config.yaml", ticket.CatalogFile}

var syncCmd = &cobra.Command{
	Use:   "sync",
	Short: "Sync ticket changes to git (stage, commit, push)",
	RunE:  runSync,
}

func init() {
	rootCmd.AddCommand(syncCmd)
}

func runSync(cmd *cobra.Command, args []string) error {
	if err := refuseIsolatedStore("sync"); err != nil {
		return err
	}

	storeRoot, err := project.CentralStoreRoot()
	if err != nil {
		return fmt.Errorf("cannot resolve central store: %w", err)
	}

	// findGitRoot is only the "is the store inside a git repo at all" gate. Its
	// answer is the enclosing repo's toplevel for a nested store, which is not
	// the directory sync operates on — see syncCentralStore.
	if _, err := findGitRoot(storeRoot); err != nil {
		return fmt.Errorf("central store is not in a git repository: %w", err)
	}

	warning := syncCentralStore(context.Background(), storeRoot)

	if jsonOutput {
		data, _ := json.MarshalIndent(map[string]any{
			"synced":  warning == "",
			"warning": warning,
		}, "", "  ")
		fmt.Println(string(data))
		return nil
	}

	if warning != "" {
		fmt.Fprintf(os.Stderr, "warning: %s\n", warning)
	} else {
		fmt.Println("sync complete")
	}
	return nil
}

// syncCentralStore performs a single sync cycle: fetch, then under the store
// lock pull, stage and commit, then push. Returns a warning message on
// problems, or empty string on success/no-op.
//
// The cycle is split around the store lock. The network half — the fetches and
// the pushes — runs outside it: any of them can hang on a remote until
// RemoteGit's timeout, and a tk writer waiting on the lock behind it would time
// out on a store nothing is changing. Everything that changes or reads the
// working tree to commit it — the rebase onto the fetched upstream, the
// unmerged-paths check, staging, the conflict-marker scan and the commit — runs
// under the exclusive lock (ticket.WithStoreLock), so no writer lands a ticket
// mid-rebase or mid-commit and no reader snapshots a half-applied merge. The
// retry after a rejected push fetches again outside the lock and re-enters it
// for its own rebase.
//
// Every git invocation runs with `-C storeRoot`, not with the repo toplevel
// findGitRoot resolves. For a store root nested inside another repo — the
// topology init's bootstrapCentralStoreGit deliberately supports, skipping
// `git init` because the enclosing repo owns history — the toplevel is that
// enclosing repo, whose worktree is not the store's. Refusing to sync there
// would silently stop syncing for stores initialized that way on purpose, so
// sync operates on the store root instead.
//
// Only the index-touching commands are scoped: staging, the staged-changes
// checks, the commit and the reset that follows a refusal all carry
// centralStorePaths, making sync and init identical consumers of it, so sync
// cannot commit or unstage anything outside the store. The remote half cannot
// be scoped — `git push` and `git rebase --autostash` act on the repository's
// current branch and whole worktree, and `-C` only sets the working directory.
// Push is kept for a nested store as long as the branch carries no commit
// outside the store: it publishes the store's commits on the owner's branch to
// the owner's own upstream and rewrites neither. The rebase is refused there
// instead, at the single choke point both callers go through — see
// pullRebaseAutostash.
func syncCentralStore(ctx context.Context, storeRoot string) string {
	// Check sync-blocked marker
	if blocked := readSyncBlocked(storeRoot); blocked != "" {
		if syncBlockResolved(storeRoot) {
			clearSyncBlocked(storeRoot)
		} else {
			return blocked
		}
	}

	// Refuse the whole cycle while the repository owning the store is mid
	// operation, before anything touches the index. A pathspec'd commit is a
	// partial commit, which git refuses outright during a merge; and for a
	// nested store the pause is usually outside centralStorePaths, so the
	// scoped guards below see a clean store and sync would commit onto the
	// owner's detached rebase HEAD, then fail to push from it. Git's own
	// refusal covers only some of these states — a conflicted revert is not one
	// of them — so this guard is what catches the rest.
	state, known := repoStateInProgress(storeRoot)
	if !known {
		msg := "sync blocked: cannot resolve the store's git directory; refusing to commit into an unknown repository state"
		writeSyncBlocked(storeRoot, msg)
		return msg
	}
	if state != "" {
		msg := fmt.Sprintf("sync blocked: %s is in progress in the repository containing the store; finish or abort it", state)
		writeSyncBlocked(storeRoot, msg)
		return msg
	}

	// Fetch first, outside the lock, so the push branch never starts from a
	// stale base. Runs every cycle regardless of local changes — without this,
	// a machine with no outgoing commits never picks up incoming ones.
	behind, msg := fetchBehind(ctx, storeRoot, "")
	if msg != "" {
		return msg
	}

	// A lock that cannot be taken is a skipped cycle, not a blocked marker: a
	// writer stuck holding it is transient, and the next cycle tries again.
	var merged bool
	if err := ticket.WithStoreLock(storeRoot, true, func() error {
		merged, _, msg = commitStoreTree(storeRoot, behind)
		return nil
	}); err != nil {
		return fmt.Sprintf("sync skipped: store lock: %v", err)
	}
	// A merge is reported, never blocked on: git has nothing left to resolve,
	// and the snapshot already keeps an epic over invalid state from reading
	// done and such a leaf out of the frontier. The report rides on whatever
	// the rest of the cycle returns — a commit the guards blocked included —
	// so a clean success is never claimed over a merged store the graph
	// refuses, and a merge is never reported as the block alone.
	report := ""
	if merged {
		report = mergedStoreWarning(storeRoot)
	}
	withReport := func(msg string) string {
		switch {
		case report == "":
			return msg
		case msg == "":
			return report
		default:
			return msg + "; " + report
		}
	}
	if msg != "" {
		return withReport(msg)
	}

	// Check for remote
	remotes, err := gitRemoteNames(storeRoot)
	if err != nil || len(remotes) == 0 {
		return withReport("") // no remote, commit-only mode
	}

	// The inspection and the push name one commit rather than HEAD, which the
	// owner can move while a push waits on the remote: what is pushed is exactly
	// the history that was inspected.
	tip := headRev(storeRoot)
	if tip == "" {
		return withReport("cannot resolve the commit to push")
	}
	n, upstream, err := unpushedStoreCommits(storeRoot, tip)
	if err != nil {
		return withReport(fmt.Sprintf("cannot count unpushed ticket commits (%v)", err))
	}
	// Every cycle pushes the ticket commits the upstream lacks, so one that
	// committed nothing still pushes those a failed push left behind, rather
	// than leaving them for the next edit, however long that is.
	switch {
	case n == 0:
		return withReport("")
	case !upstream:
		// Without an upstream there is no branch to push to by name, and a bare
		// push follows push.default, which under matching publishes every branch
		// the remote also has. The commits stay unpushed, a failure for as long
		// as it lasts rather than a clean cycle.
		return withReport(fmt.Sprintf("%d ticket commit(s) unpushed: the store's branch has no upstream; set one with git push -u", n))
	}
	remote, pushRemote, ref, err := upstreamTarget(storeRoot)
	if err != nil {
		return withReport(fmt.Sprintf("cannot resolve the branch's upstream to push to (%v)", err))
	}
	// A branch that publishes somewhere other than the remote it tracks — a
	// fork workflow's branch.<name>.pushRemote or remote.pushDefault — is not
	// pushed to its upstream behind the owner's back, nor to the push remote,
	// whose history the cycle never inspected.
	if pushRemote != remote {
		return withReport(fmt.Sprintf("sync pending: %d ticket commit(s) unpushed; the branch tracks %s but pushes to %s, and sync pushes only to the remote it tracks; push the branch yourself, or point its push remote at %s", n, remote, pushRemote, remote))
	}
	if msg := foreignCommitsPending(storeRoot, tip, n); msg != "" {
		return withReport(msg)
	}

	pushOut, err := journal.RemoteGit(ctx, storeRoot, "push", remote, tip+":"+ref)
	if err == nil {
		clearSyncBlocked(storeRoot)
		return withReport("")
	}
	// A push the cycle's end killed is not a rejection: no rebase starts on a
	// process that is shutting down.
	if ctx.Err() != nil {
		return withReport(fmt.Sprintf("sync stopped: git push interrupted (%v)", ctx.Err()))
	}
	// Nor is one that ran out its time: the remote it hung on is the one the
	// retry's fetch would wait on next. The ticket commits stay unpushed, and
	// the next cycle pushes them.
	if errors.Is(err, context.DeadlineExceeded) {
		msg := "git push timed out"
		if out := strings.TrimSpace(string(pushOut)); out != "" {
			msg += fmt.Sprintf(" (%s)", ticket.SanitizeControl(out))
		}
		return withReport(msg)
	}

	// Push failed — fetch, rebase --autostash onto the upstream and retry,
	// handing down the push's own output. The retry runs on any push failure,
	// not only a rejection, and the rebase fixes none of the others, so that
	// output is the only account of why the push failed, and it is composed
	// into the message and the marker there.
	if _, msg := fetchBehind(ctx, storeRoot, string(pushOut)); msg != "" {
		return withReport(msg)
	}
	var moved bool
	if err := ticket.WithStoreLock(storeRoot, true, func() error {
		moved, msg = rebasePull(storeRoot, string(pushOut))
		return nil
	}); err != nil {
		return withReport(fmt.Sprintf("sync skipped: store lock: %v", err))
	}
	if msg != "" {
		return withReport(msg)
	}
	if moved && report == "" {
		report = mergedStoreWarning(storeRoot)
	}

	// The rebase replays whatever the branch carries now, commits made while
	// the first push was out included, so the tip it leaves is inspected
	// afresh before it goes.
	if tip = headRev(storeRoot); tip == "" {
		return withReport("cannot resolve the commit to push")
	}
	if msg := foreignCommitsPending(storeRoot, tip, n); msg != "" {
		return withReport(msg)
	}
	if out, err := journal.RemoteGit(ctx, storeRoot, "push", remote, tip+":"+ref); err != nil {
		return withReport(fmt.Sprintf("git push failed after rebase (%s)", ticket.SanitizeControl(strings.TrimSpace(string(out)))))
	}

	clearSyncBlocked(storeRoot)
	return withReport("")
}

// foreignCommitsPending holds the push of tip while the history it adds to the
// upstream carries commits outside the store — the enclosing repo owner's
// work, in a nested store — since the push would publish those too, whether
// the cycle committed a ticket edit or is retrying one left behind. It returns
// the pending warning, or "" when tip may go. n is the ticket commits waiting,
// for the warning.
func foreignCommitsPending(storeRoot, tip string, n int) string {
	foreign, err := outgoingCommits(storeRoot, tip, true, outsideStorePaths())
	switch {
	case err != nil:
		return fmt.Sprintf("cannot count unpushed commits outside the store (%v)", err)
	case foreign > 0:
		return fmt.Sprintf("sync pending: %d ticket commit(s) unpushed; the branch also carries %d commit(s) outside the store, which sync does not publish on its own; push the branch yourself", n, foreign)
	}
	return ""
}

// commitStoreTree is the half of a cycle that touches the working tree,
// called with the exclusive store lock held: the rebase onto the upstream when
// the fetch found the branch behind, the guards, staging and the commit. It
// reports whether the rebase moved HEAD — the tree now holds commits from elsewhere —
// and whether a commit was made, or the warning that stopped it.
func commitStoreTree(storeRoot string, behind bool) (merged, committed bool, msg string) {
	if behind {
		if merged, msg = rebasePull(storeRoot, ""); msg != "" {
			return false, false, msg
		}
	}

	// Refuse to proceed if the working tree has unmerged paths. `rebase
	// --autostash` exits 0 even when the autostash pop conflicts, so a stash
	// pop conflict on config.yaml would otherwise be staged and committed
	// verbatim with the conflict markers intact.
	if msg := checkUnmergedPaths(storeRoot); msg != "" {
		writeSyncBlocked(storeRoot, msg)
		return merged, false, msg
	}

	// Stage only tk-managed paths (tickets directory and shared config), and
	// collect the ones that actually have staged changes. `git commit` errors on
	// a pathspec it knows nothing about, while a diff pathspec matching nothing
	// simply reports no changes — the same asymmetry init's bootstrap handles.
	var changed []string
	for _, path := range centralStorePaths {
		// `git add` on a pathspec that matches nothing is a hard error, and a
		// store with no tickets yet — or whose shared config was deleted — has
		// nothing at that path. Only absence is skippable: a swallowed add
		// failure, an enclosing `.gitignore` covering the store root among
		// them, leaves sync finding nothing staged and returning the no-op
		// forever with nothing in the log. Both failures write the blocked
		// marker like every other terminal refusal here — the gitignored case is
		// permanent rather than transient, and without a marker `tk status`
		// reports `ok` forever while every cycle fails.
		if _, err := os.Stat(filepath.Join(storeRoot, path)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			msg := fmt.Sprintf("sync blocked: central store stat %s failed: %v", path, err)
			writeSyncBlocked(storeRoot, msg)
			return merged, false, msg
		}
		if out, err := exec.Command("git", "-C", storeRoot, "add", "--", path).CombinedOutput(); err != nil {
			msg := fmt.Sprintf("sync blocked: git add %s failed: %v (%s)", path, err, ticket.SanitizeControl(strings.TrimSpace(string(out))))
			writeSyncBlocked(storeRoot, msg)
			return merged, false, msg
		}
		diff := exec.Command("git", "-C", storeRoot, "diff", "--cached", "--quiet", "--", path)
		if err := diff.Run(); err != nil {
			changed = append(changed, path)
		}
	}
	if len(changed) == 0 {
		return merged, false, "" // nothing to commit
	}

	// Belt-and-braces: scan staged blobs for unresolved conflict markers
	// before committing. Catches any path we might add that slipped through
	// the unmerged-paths check.
	//
	// The scan reads the index (`git show :<name>`) while the commit below is a
	// partial commit, which builds its tree from HEAD plus the *working tree*
	// contents of the named paths, not those index entries. The add immediately
	// above makes the two agree in practice, and the store lock held across
	// both keeps a tk writer from rewriting a ticket in between; a writer that
	// bypasses the boundary is the remaining gap. The guard is a net, not a
	// proof.
	if msg := checkStagedConflictMarkers(storeRoot); msg != "" {
		// Scoped like everything else here: a bare `git reset` would unstage the
		// enclosing repo owner's work along with ours.
		resetArgs := append([]string{"-C", storeRoot, "reset", "--"}, centralStorePaths...)
		exec.Command("git", resetArgs...).Run()
		writeSyncBlocked(storeRoot, msg)
		return merged, false, msg
	}

	// Commit
	commitArgs := append([]string{"-C", storeRoot, "commit", "-m", "tk: sync tickets", "--"}, changed...)
	if out, err := exec.Command("git", commitArgs...).CombinedOutput(); err != nil {
		return merged, false, fmt.Sprintf("git commit failed: %v (%s)", err, ticket.SanitizeControl(strings.TrimSpace(string(out))))
	}
	return merged, true, ""
}

// rebasePull runs pullRebaseAutostash and reports whether it moved HEAD —
// the only sign, short of diffing trees, that commits from elsewhere landed
// in the working tree and the store may now hold what another machine wrote.
// Called with the store lock held, like the pull itself.
func rebasePull(storeRoot, pushOut string) (moved bool, msg string) {
	before := headRev(storeRoot)
	if msg := pullRebaseAutostash(storeRoot, pushOut); msg != "" {
		return false, msg
	}
	return headRev(storeRoot) != before, ""
}

// headRev is the commit HEAD names, or "" when git cannot say. Two unanswered
// reads compare equal, so an unresolvable HEAD reports no merge rather than
// one — the pull that would have moved it fails on its own account.
func headRev(storeRoot string) string {
	out, err := exec.Command("git", "-C", storeRoot, "rev-parse", "HEAD").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// maxMergedStoreLines bounds the causes one merged-store warning carries; the
// tail keeps the count honest, the way logForeignUnmergedPaths caps its list.
const maxMergedStoreLines = 5

// mergedStoreWarning reads the store a rebase pull just changed and reports
// the invalid graph state the merge brought in: whatever the snapshot could
// not read, and every ticket whose parent relationship the graph refuses. It
// is a report and never a block — git has nothing left to resolve, and the
// snapshot already keeps such an epic from reading done and such a leaf out
// of the frontier — so the cycle carries on and the warning names what
// `tk audit` will list.
//
// Read after the store lock is released, not under it: the snapshot takes the
// shared lock itself and the lock is not reentrant (see ticket.WithStoreLock).
// A write landing in between passed validation against this same merged
// tree, so what the snapshot reports is still what the merge left.
func mergedStoreWarning(storeRoot string) string {
	snap, err := ticket.NewMultiStore(filepath.Join(storeRoot, "tickets")).Snapshot()
	if err != nil {
		return fmt.Sprintf("sync: merged store could not be read (%s) — run tk audit", ticket.SanitizeControl(err.Error()))
	}
	lines := snap.Diagnostics()
	diagnostics := len(lines)
	invalid := 0
	for _, t := range snap.Tickets {
		if issue := ticket.RelationshipIssue(t); issue != "" {
			invalid++
			lines = append(lines, issue)
		}
	}
	if snap.Complete && invalid == 0 {
		return ""
	}
	if len(lines) > maxMergedStoreLines {
		lines = append(lines[:maxMergedStoreLines], fmt.Sprintf("+%d more", len(lines)-maxMergedStoreLines))
	}
	// Filenames and IDs in these lines arrived over git from other machines,
	// and the warning reaches the serve log and `tk status`.
	for i, line := range lines {
		lines[i] = ticket.SanitizeControl(line)
	}
	return fmt.Sprintf("sync: merged store has %d diagnostic(s) and %d invalid relationship(s); epics cannot certify completion and affected leaves are not runnable — run tk audit (%s)", diagnostics, invalid, strings.Join(lines, "; "))
}

// checkUnmergedPaths returns a non-empty warning when the store's paths have
// unmerged entries. Used as a guard before staging — a non-empty result means
// a previous merge or stash pop left conflicts in the index. Scoped to
// centralStorePaths so a conflict elsewhere in an enclosing repo, which sync
// neither created nor can resolve, does not block the store's own syncing.
// `ls-files` reports paths relative to its working directory.
func checkUnmergedPaths(storeRoot string) string {
	args := append([]string{"-C", storeRoot, "ls-files", "-u", "--"}, centralStorePaths...)
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return ""
	}
	if len(strings.TrimSpace(string(out))) == 0 {
		return ""
	}
	paths := map[string]struct{}{}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		// Format: <mode> <sha> <stage>\t<path>
		if i := strings.IndexByte(line, '\t'); i >= 0 {
			paths[line[i+1:]] = struct{}{}
		}
	}
	names := make([]string, 0, len(paths))
	for p := range paths {
		// Belt-and-braces against the same forging the conflict-marker scan
		// guards: `ls-files` C-quotes a path holding control characters, so
		// nothing raw reaches here today, but that is git's choice of output
		// format rather than a guarantee this message can rely on.
		names = append(names, ticket.SanitizeControl(p))
	}
	return fmt.Sprintf("sync blocked: unmerged paths in working tree (%s); resolve manually", strings.Join(names, ", "))
}

// checkStagedConflictMarkers scans the store's staged blobs for git merge
// conflict marker lines. Returns a non-empty warning when any are found.
//
// The names must feed straight into `git show :<path>`, which resolves index
// paths from the repo toplevel and rejects a working-directory-relative one, so
// the scan pins the two settings that decide how `diff --cached --name-only`
// prints them rather than inheriting the user's config. `core.quotePath`
// defaults to true, which octal-escapes and quotes any non-ASCII name — and
// slugifyTitle keeps Unicode letters, so tk itself writes such names; a
// user-set `diff.relative` would report store-relative names instead of
// toplevel-relative ones. Either way every `git show` would miss, and a staged
// ticket carrying conflict markers would be committed and pushed. `-z` removes
// the last encoding variable by delimiting with NUL. Pinned that way the names
// are toplevel-relative and verbatim whatever the user's config says, so they
// always feed straight through.
//
// A failing invocation blocks rather than reporting no markers. `--no-relative`
// needs git 2.28+, so on an older git the guard would otherwise vanish silently
// every cycle and let conflict-markered content that arrived over git from
// another machine be pushed on to every other machine. Same unknown-is-not-none
// split repoStateInProgress makes.
func checkStagedConflictMarkers(storeRoot string) string {
	args := append([]string{"-C", storeRoot, "-c", "core.quotePath=false", "diff", "--cached", "--name-only", "--no-relative", "-z", "--"}, centralStorePaths...)
	out, err := exec.Command("git", args...).Output()
	if err != nil {
		return fmt.Sprintf("sync blocked: cannot list the store's staged files to scan for merge conflict markers: %v", err)
	}
	for _, name := range strings.Split(string(out), "\x00") {
		if name == "" {
			continue
		}
		blob, err := exec.Command("git", "-C", storeRoot, "show", ":"+name).Output()
		if err != nil {
			continue
		}
		if hasConflictMarker(blob) {
			// `-z` hands the name over raw, and git permits newlines and other
			// control characters in a path. A ticket filename arrives over git
			// from other machines, so without this it can forge lines in a
			// message `tk status` prints and `tk serve` writes to its log.
			return fmt.Sprintf("sync blocked: staged %s contains merge conflict markers; resolve manually", ticket.SanitizeControl(name))
		}
	}
	return ""
}

func hasConflictMarker(content []byte) bool {
	for _, line := range strings.Split(string(content), "\n") {
		if strings.HasPrefix(line, "<<<<<<< ") ||
			strings.HasPrefix(line, ">>>>>>> ") ||
			line == "=======" {
			return true
		}
	}
	return false
}

// fetchBehind fetches origin and reports whether the current branch is behind
// its upstream, for the rebase the caller then runs under the store lock.
// Returns a warning (and writes the sync-blocked marker) when the fetch fails,
// or empty string on success / no remote / no upstream. Nothing here touches
// the working tree, which is what lets it run outside the lock.
//
// pushOut is the failed push's raw output when the retry path calls this, and
// empty for the pre-flight fetch; it is appended to a fetch failure the way
// pullRebaseAutostash appends it to its own.
func fetchBehind(ctx context.Context, storeRoot, pushOut string) (behind bool, msg string) {
	remotes, err := gitRemoteNames(storeRoot)
	if err != nil || len(remotes) == 0 {
		return false, ""
	}

	// Skip when no upstream is configured for the current branch.
	if err := exec.Command("git", "-C", storeRoot, "rev-parse", "--abbrev-ref", "@{u}").Run(); err != nil {
		return false, ""
	}

	if out, err := journal.RemoteGit(ctx, storeRoot, "fetch"); err != nil {
		msg := fmt.Sprintf("sync blocked: git fetch failed (%s)", ticket.SanitizeControl(strings.TrimSpace(string(out))))
		if cause := strings.TrimSpace(pushOut); cause != "" {
			msg = fmt.Sprintf("%s (git push failed: %s)", msg, ticket.SanitizeControl(cause))
		}
		writeSyncBlocked(storeRoot, msg)
		return false, msg
	}

	return behindUpstream(storeRoot), ""
}

// pullRebaseAutostash runs the local half of the rebase pull both the
// pre-flight pull and the post-rejection retry need — `git rebase --autostash`
// onto the upstream the caller fetched outside the store lock, so nothing under
// the lock waits on a remote — writing the blocked marker and returning a
// warning on failure. It aborts only a rebase it started itself: `git rebase
// --abort` on one sync did not start discards the repo owner's in-progress
// rebase and every commit they made during it, so an unresolvable state counts
// as pre-existing.
//
// The rebase is refused outright when the store root is not the repository's
// own toplevel. `rebase --autostash` acts on the repository's current branch
// and whole worktree, and `-C` only sets the working directory, so for a store
// nested inside a repo tk does not own it stashes that owner's entire
// uncommitted worktree, rebases their current branch onto its upstream and pops
// the stash — on `tk serve`'s unattended five-second loop. That is the only
// genuinely destructive remote operation sync has, and refusing it costs only
// the diverged case: push keeps publishing the store's commits whenever the
// branch is not behind. Continuing with a warning was rejected, since it still
// rewrites someone else's branch unattended; so was refusing the whole remote
// half, which leaves the nested topology init's bootstrapCentralStoreGit
// deliberately supports half-functional.
//
// pushOut is the failed push's raw output when the retry path calls this, and
// empty for the pre-flight pull. It is appended to whatever refusal or failure
// comes out, so one blocked cycle has one message and one marker write.
//
// The rebase's own output and the failed push's are both filtered before they
// reach the message, per writeSyncBlocked. Filtered here rather than at the
// call sites, which cannot then forget.
func pullRebaseAutostash(storeRoot, pushOut string) string {
	msg := nestedRebaseRefusal(storeRoot)
	if msg == "" {
		rebasing := rebaseInProgress(storeRoot)
		out, err := exec.Command("git", "-C", storeRoot, "rebase", "--autostash", "@{u}").CombinedOutput()
		if err == nil {
			logForeignUnmergedPaths(storeRoot)
			return ""
		}
		aborted := ""
		if !rebasing {
			exec.Command("git", "-C", storeRoot, "rebase", "--abort").Run()
			aborted = "; aborted rebase"
		}
		logForeignUnmergedPaths(storeRoot)
		msg = fmt.Sprintf("sync blocked: git rebase --autostash failed%s (%s)", aborted, ticket.SanitizeControl(strings.TrimSpace(string(out))))
	}
	if cause := strings.TrimSpace(pushOut); cause != "" {
		msg = fmt.Sprintf("%s (git push failed: %s)", msg, ticket.SanitizeControl(cause))
	}
	writeSyncBlocked(storeRoot, msg)
	return msg
}

// syncBlockedRefusePrefix leads every marker the nested-store rebase gate
// writes, and is what syncBlockResolved identifies its own marker by. Not
// full-text equality: the retry path appends the failed push's output to the
// same message, and either half's wording can be edited, both of which would
// switch the hold off with nothing at the call site to show it.
const syncBlockedRefusePrefix = "sync blocked: refusing to rebase and autostash "

// nestedRebaseRefusal returns the blocked message when the store root is not
// the toplevel of the repository it sits in, or "" when the rebase pull may
// run. `git rev-parse --show-toplevel` resolves symlinks and the store root as
// tk computes it may not be, so both sides are canonicalized before comparing —
// otherwise every store under a symlinked home or temp dir reads as nested.
//
// An unanswerable comparison counts as nested: refusing to rebase a repository
// we cannot identify is the safe side, the same unknown-is-not-none split
// repoStateInProgress makes.
func nestedRebaseRefusal(storeRoot string) string {
	unresolved := syncBlockedRefusePrefix + "a repository tk may not own: cannot resolve the repository containing the store"
	top, err := findGitRoot(storeRoot)
	if err != nil {
		return unresolved
	}
	resolvedTop, topErr := filepath.EvalSymlinks(top)
	resolvedStore, storeErr := filepath.EvalSymlinks(storeRoot)
	if topErr != nil || storeErr != nil {
		return unresolved
	}
	if resolvedTop == resolvedStore {
		return ""
	}
	msg := fmt.Sprintf("%s%s, the repository the store is nested inside and tk does not own", syncBlockedRefusePrefix, ticket.SanitizeControl(top))
	// The instruction to reconcile is only true when there is something to
	// reconcile. The post-push-failure retry reaches this for any failed push,
	// a hook's rejection among them, and a marker sending someone to
	// resolve a divergence that does not exist is worse than one that states
	// the refusal alone — the caller carries the push's own error alongside it.
	if behindUpstream(storeRoot) {
		msg += "; reconcile the divergence there by hand (git pull --rebase) and sync resumes"
	}
	return msg
}

// logForeignUnmergedPaths reports unmerged paths anywhere in the repository
// that fall outside centralStorePaths, on both exits of the rebase pull.
// `rebase --autostash` exits 0 even when the autostash pop conflicts,
// and the blocking guard is scoped to the store's own paths on purpose, so a
// pop this sync just caused in the repo owner's files would otherwise leave no
// trace anywhere. The failure exit writes the blocked marker, but that carries
// only git's output, and when the pull refuses to start over unmerged files the
// owner left behind, that output names none of them. An aborted rebase adds
// none of its own: the abort resets to the commit the autostash was taken on,
// so re-applying it cannot conflict. A log line — it reaches the serve log and
// the CLI's stderr — is the only place the names appear, and paths inside
// centralStorePaths stay checkUnmergedPaths' job rather than being reported
// twice.
//
// The line states what is observed and not what caused it: an unmerged path the
// owner left behind — a stash pop of their own, which leaves no MERGE_HEAD and
// so passes the pre-flight state guard — is indistinguishable here from one
// this pull just made, and telling them apart would need a snapshot taken
// before the pull for a signal that only reports.
func logForeignUnmergedPaths(storeRoot string) {
	// `ls-files -u` with no pathspec lists only what is under the working
	// directory, so `:/` re-roots the pathspec at the repo toplevel. Defensive
	// rather than load-bearing today: this runs only after nestedRebaseRefusal
	// returned "", which means the store root is the toplevel and the two
	// spellings list the same thing. It costs nothing and keeps the scan honest
	// if the gate above it is ever narrowed.
	//
	// The two encoding flags travel together the way checkStagedConflictMarkers
	// pins them, and here the path feeds a comparison rather than only a message:
	// a name that arrives C-quoted fails the `tickets/` prefix test, so a conflict
	// inside the store gets reported as being outside it. `core.quotePath`
	// defaults to true, which quotes and octal-escapes any non-ASCII name — and
	// slugifyTitle keeps Unicode letters, so tk writes such names itself; turning
	// it off still leaves a name holding a control character quoted, which git
	// permits and this store sees, since ticket files arrive over git from other
	// machines. `-z` is what removes the quoting entirely, delimiting with NUL
	// instead, and hands the name over raw for both the comparison and
	// SanitizeControl below.
	out, err := exec.Command("git", "-C", storeRoot, "-c", "core.quotePath=false", "ls-files", "-u", "-z", "--", ":/").Output()
	if err != nil {
		// Fail open: this scan only reports, and the store's own paths are
		// blocked on by checkUnmergedPaths whether or not it runs. Blocking a
		// sync on an advisory scan would trade a missing log line for a store
		// that stops syncing.
		return
	}
	seen := map[string]struct{}{}
	var names []string
	for _, rec := range strings.Split(string(out), "\x00") {
		// Format: <mode> <sha> <stage>\t<path>, one record per stage.
		i := strings.IndexByte(rec, '\t')
		if i < 0 {
			continue
		}
		path := rec[i+1:]
		if _, dup := seen[path]; dup || insideCentralStorePaths(path) {
			continue
		}
		seen[path] = struct{}{}
		// Same forging risk the other guards sanitize against: a path arrives
		// over git from another machine and can otherwise inject whole lines
		// into the serve log.
		names = append(names, ticket.SanitizeControl(path))
	}
	if len(names) == 0 {
		return
	}
	if len(names) > maxForeignUnmergedPaths {
		names = append(names[:maxForeignUnmergedPaths], fmt.Sprintf("+%d more", len(names)-maxForeignUnmergedPaths))
	}
	log.Printf("sync: unmerged paths outside the store after git rebase --autostash (%s); resolve them in the enclosing repository", strings.Join(names, ", "))
}

// maxForeignUnmergedPaths bounds the names one log line carries. The scan is
// repo-wide, unlike the store-scoped checkUnmergedPaths, so a conflict spanning
// a large tree would otherwise put every name in a single record; the tail
// keeps the count honest.
const maxForeignUnmergedPaths = 10

// insideCentralStorePaths reports whether a store-root-relative path is one of
// the tk-managed paths. The directory entry in centralStorePaths carries a
// trailing slash and matches by prefix; a file entry matches exactly.
func insideCentralStorePaths(path string) bool {
	for _, p := range centralStorePaths {
		if strings.HasSuffix(p, "/") {
			if strings.HasPrefix(path, p) {
				return true
			}
		} else if path == p {
			return true
		}
	}
	return false
}

// behindUpstream reports whether the current branch has commits to pull. An
// unanswerable count reads as not behind: the pull it gates is the operation
// that would find out anyway, and no rebase runs on a guess.
func behindUpstream(storeRoot string) bool {
	out, err := exec.Command("git", "-C", storeRoot, "rev-list", "--count", "HEAD..@{u}").Output()
	if err != nil {
		return false
	}
	return strings.TrimSpace(string(out)) != "0"
}

// repoStateInProgress names the git operation underway in the repository that
// owns storeRoot, or "" when there is none. The second return is false when git
// cannot say where its git dir is: unknown is not the same as none, and callers
// treat it as blocking.
//
// Ask git rather than assuming <storeRoot>/.git — a nested store has none of
// its own, and joining a path that cannot exist reports every rebase as
// finished.
//
// The list must cover every pause, not just the ones git itself refuses a
// partial commit during: determine_whence keys only on MERGE_HEAD,
// CHERRY_PICK_HEAD and the rebase directories, so a conflicted `git revert`
// leaves unmerged paths that sync's scoped guards cannot see and a
// `git commit -- <paths>` that succeeds anyway, committing onto a mid-revert
// index.
func repoStateInProgress(storeRoot string) (string, bool) {
	out, err := exec.Command("git", "-C", storeRoot, "rev-parse", "--absolute-git-dir").Output()
	if err != nil {
		return "", false
	}
	gitDir := strings.TrimSpace(string(out))

	for _, s := range []struct{ entry, state string }{
		{"rebase-merge", stateRebase},
		{"rebase-apply", stateRebase},
		{"MERGE_HEAD", stateMerge},
		{"CHERRY_PICK_HEAD", stateCherryPick},
		{"REVERT_HEAD", stateRevert},
		{"sequencer", stateSequence},
	} {
		if _, err := os.Stat(filepath.Join(gitDir, s.entry)); err == nil {
			return s.state, true
		}
	}
	return "", true
}

// rebaseInProgress reports whether a rebase is already underway before sync
// runs a rebase of its own. `git rebase --abort` on a rebase sync did
// not start discards the repo owner's in-progress rebase and every commit they
// made during it, so an unresolvable state counts as one: a skipped abort
// leaves a rebase for someone to finish, an unwarranted one destroys work.
func rebaseInProgress(storeRoot string) bool {
	state, known := repoStateInProgress(storeRoot)
	return !known || state == stateRebase
}

// findGitRoot walks up from path to find the directory containing .git.
func findGitRoot(path string) (string, error) {
	out, err := exec.Command("git", "-C", path, "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("not a git repository: %s", path)
	}
	return strings.TrimSpace(string(out)), nil
}

// syncInterval returns the configured interval or the default.
func syncInterval() time.Duration {
	cfg, err := project.Load()
	if err != nil {
		return defaultSyncInterval
	}
	if cfg.SyncInterval == "" {
		return defaultSyncInterval
	}
	d, err := time.ParseDuration(cfg.SyncInterval)
	if err != nil || d <= 0 {
		return defaultSyncInterval
	}
	return d
}

func gitRemoteNames(storeRoot string) ([]string, error) {
	out, err := exec.Command("git", "-C", storeRoot, "remote").Output()
	if err != nil {
		return nil, err
	}
	var names []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line = strings.TrimSpace(line); line != "" {
			names = append(names, line)
		}
	}
	return names, nil
}

// unpushedStoreCommits counts the commits in tip's history that touch
// centralStorePaths and that no remote holds yet: the ones the current branch's
// upstream lacks, or, when it has no upstream (upstream false), the ones no
// remote-tracking ref holds. Commits outside the store do not count: in a store
// nested in a repo tk does not own they are the owner's work, and a cycle that
// committed nothing has no business publishing it.
func unpushedStoreCommits(storeRoot, tip string) (n int, upstream bool, err error) {
	upstream = exec.Command("git", "-C", storeRoot, "rev-parse", "--verify", "--quiet", "@{u}").Run() == nil
	n, err = outgoingCommits(storeRoot, tip, upstream, centralStorePaths)
	return n, upstream, err
}

// outgoingCommits counts the commits in tip's history that touch pathspec
// (relative to storeRoot) and that the current branch's upstream lacks, or,
// without one, that no remote-tracking ref holds. --full-history walks every
// parent of a merge: by default git follows only a parent the merge's tree
// matches on pathspec, so a merged branch whose changes cancel out would count
// as nothing while its commits still go out with the push.
func outgoingCommits(storeRoot, tip string, upstream bool, pathspec []string) (int, error) {
	args := []string{"-C", storeRoot, "rev-list", "--count", "--full-history", "@{u}.." + tip}
	if !upstream {
		args = []string{"-C", storeRoot, "rev-list", "--count", "--full-history", tip, "--not", "--remotes"}
	}
	out, err := exec.Command("git", append(append(args, "--"), pathspec...)...).Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(string(out)))
}

// outsideStorePaths is the pathspec for everything in the repository but
// centralStorePaths: its whole tree from the top, less each store path.
func outsideStorePaths() []string {
	spec := []string{":(top)"}
	for _, path := range centralStorePaths {
		spec = append(spec, ":(exclude)"+path)
	}
	return spec
}

// upstreamTarget names the remote the current branch tracks and the branch it
// tracks there, for a push that names both, so the push carries only the
// inspected history whatever push.default says — matching would publish every
// branch the remote also has. pushRemote is where git itself would push the
// branch: branch.<name>.pushRemote, else remote.pushDefault, else the tracked
// remote.
func upstreamTarget(storeRoot string) (remote, pushRemote, ref string, err error) {
	head, err := exec.Command("git", "-C", storeRoot, "symbolic-ref", "-q", "HEAD").Output()
	if err != nil {
		return "", "", "", fmt.Errorf("HEAD is not on a branch")
	}
	branch := strings.TrimSpace(string(head))
	out, err := exec.Command("git", "-C", storeRoot, "for-each-ref", "--format=%(upstream:remotename)%00%(upstream:remoteref)%00%(push:remotename)", branch).Output()
	if err != nil {
		return "", "", "", err
	}
	fields := strings.Split(strings.TrimSpace(string(out)), "\x00")
	if len(fields) != 3 || fields[0] == "" || fields[1] == "" || fields[2] == "" {
		return "", "", "", fmt.Errorf("no upstream remote and branch for %s", branch)
	}
	return fields[0], fields[2], fields[1], nil
}

func readSyncBlocked(storeRoot string) string {
	data, err := os.ReadFile(filepath.Join(storeRoot, syncBlockedFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// writeSyncBlocked records why a cycle stopped, in a file `tk status` prints
// back on every later run and `tk serve` copies into its log.
//
// Every git output a caller interpolates into msg — fetch, add, pull, push —
// has been through ticket.SanitizeControl first, as have the paths the guards
// name. That output carries the remote's own transport and hook text and the
// names of files that arrived over git from other machines, so raw control
// characters would forge status and serve-log lines and drive the terminal long
// after the cycle that wrote them. Each is filtered where the message is built,
// which is also where the same text is returned as the cycle's warning, so the
// two cannot disagree.
func writeSyncBlocked(storeRoot, msg string) {
	os.WriteFile(filepath.Join(storeRoot, syncBlockedFile), []byte(msg+"\n"), 0o644)
}

func clearSyncBlocked(storeRoot string) {
	os.Remove(filepath.Join(storeRoot, syncBlockedFile))
}

// syncBlockResolved checks if the conflict that caused the block is gone.
func syncBlockResolved(storeRoot string) bool {
	// Unresolved while the repository is still mid rebase, merge, cherry-pick or
	// revert, and while git cannot say which — same detection the pre-flight
	// guard runs, so the two cannot disagree about the state.
	if state, known := repoStateInProgress(storeRoot); !known || state != "" {
		return false
	}
	// Also unresolved when the working tree still has unmerged paths (e.g.
	// after an autostash pop conflict, where no rebase dir exists).
	if checkUnmergedPaths(storeRoot) != "" {
		return false
	}
	// The marker the nested-store gate wrote stands while the divergence it
	// refuses to rebase away is still there. Without this it is cleared at the
	// top of every cycle and rewritten by the gate moments later, leaving
	// `tk status` reporting ok in the window between. It cannot wedge: the pair
	// tested here is what the gate itself keys on, and once the owner reconciles
	// their branch contains its upstream, so the remote-tracking ref the last
	// fetch left behind already reports not behind.
	//
	// Scoped to that marker by its fixed lead, and only while the gate would
	// still refuse: a marker written for any other cause falls through and is
	// replaced next cycle with whatever reason still applies, so fixing the
	// cause a marker names always changes what the user is told.
	if strings.HasPrefix(readSyncBlocked(storeRoot), syncBlockedRefusePrefix) && nestedRebaseRefusal(storeRoot) != "" {
		return !behindUpstream(storeRoot)
	}
	return true
}
