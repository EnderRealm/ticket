package journal

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// GitCommit represents a parsed git log entry.
type GitCommit struct {
	SHA    string
	TS     string
	Author string
	Msg    string
}

// CollectCommits runs git log and returns commits in chronological order.
// If lastSHA is provided, returns commits after that SHA. If lastSHA is empty
// or the SHA range fails (history rewrite), falls back to --since=registeredAt.
func CollectCommits(repoPath, lastSHA, registeredAt string) ([]GitCommit, error) {
	return collectCommitsTo(repoPath, lastSHA, registeredAt, "HEAD")
}

// collectCommitsTo is CollectCommits walking the history of tip rather than
// HEAD.
func collectCommitsTo(repoPath, lastSHA, registeredAt, tip string) ([]GitCommit, error) {
	args := []string{"-C", repoPath, "log", "--reverse", "--pretty=format:%H%x1f%cI%x1f%an%x1f%B%x1e"}
	if strings.TrimSpace(lastSHA) != "" {
		args = append(args, fmt.Sprintf("%s..%s", strings.TrimSpace(lastSHA), tip))
	} else {
		if strings.TrimSpace(registeredAt) != "" {
			args = append(args, "--since="+strings.TrimSpace(registeredAt))
		}
		args = append(args, tip)
	}

	out, err := exec.Command("git", args...).Output()
	if err != nil {
		if strings.TrimSpace(lastSHA) != "" {
			return collectCommitsTo(repoPath, "", registeredAt, tip)
		}
		return nil, fmt.Errorf("git log failed at %s: %v", repoPath, err)
	}

	records := strings.Split(string(out), "\x1e")
	commits := make([]GitCommit, 0, len(records))
	for _, record := range records {
		record = strings.TrimSpace(record)
		if record == "" {
			continue
		}
		parts := strings.SplitN(record, "\x1f", 4)
		if len(parts) < 4 {
			continue
		}
		commits = append(commits, GitCommit{
			SHA:    parts[0],
			TS:     parts[1],
			Author: parts[2],
			Msg:    strings.TrimSpace(parts[3]),
		})
	}
	return commits, nil
}

// LandedCommits is CollectCommits over the history that lands tickets in
// repoPath (see landingTip), for the watch cycle and for tk recompute, which
// rebuilds the journal the cycle appends to and so has to walk the same
// commits. Only the watch cycle fetches: a commit recorded in the journal is
// one the cycle skips, so recompute walks the upstream as last fetched and
// leaves whatever a fetch would bring in for the cycle to journal and land. ok
// is false, with warning saying why, when the checkout has no pushed history
// to walk; warning alone is a failed fetch.
func LandedCommits(ctx context.Context, repoPath, lastSHA, registeredAt string, fetch bool) (commits []GitCommit, warning string, ok bool, err error) {
	tip, warning, ok := landingTip(ctx, repoPath, fetch)
	if !ok {
		return nil, warning, false, nil
	}
	commits, err = collectCommitsTo(repoPath, lastSHA, registeredAt, tip)
	return commits, warning, true, err
}

// landingTip is the ref whose history lands tickets in repoPath: the
// checked-out branch's remote-tracking upstream, fetched first when fetch is
// set, so a commit lands once it is pushed — from this checkout or any other,
// while this one's branch is behind — and never while it is only local. The
// fetch updates remote-tracking refs alone; the working tree and the local
// branch are not touched.
//
// A repository with no remote has nowhere to push, so it lands from HEAD as it
// always has. Nothing lands (ok false), and the warning says why, when the
// remotes cannot be listed or the branch has no upstream under refs/remotes/ —
// one tracking a local branch included, whose commits are no more pushed than
// HEAD's. A failed fetch is a warning, and the upstream as the last fetch left
// it is walked.
func landingTip(ctx context.Context, repoPath string, fetch bool) (tip, warning string, ok bool) {
	out, err := exec.Command("git", "-C", repoPath, "remote").Output()
	if err != nil {
		return "", fmt.Sprintf("git remote failed (%v), so no commit is known to be pushed and none lands", err), false
	}
	if strings.TrimSpace(string(out)) == "" {
		return "HEAD", "", true
	}
	out, err = exec.Command("git", "-C", repoPath, "rev-parse", "--symbolic-full-name", "@{u}").Output()
	upstream := strings.TrimSpace(string(out))
	if err != nil || !strings.HasPrefix(upstream, "refs/remotes/") {
		return "", "the checked-out branch has no upstream on a remote, so no commit is known to be pushed and none lands; set one with git branch --set-upstream-to", false
	}
	if !fetch {
		return upstream, "", true
	}
	if out, err := RemoteGit(ctx, repoPath, "fetch", "--quiet"); err != nil {
		warning = fmt.Sprintf("git fetch failed, landing from the upstream as last fetched (%s)", ticket.SanitizeControl(strings.TrimSpace(string(out))))
	}
	return upstream, warning, true
}

// remoteGitTimeout bounds one git command that talks to a remote.
const remoteGitTimeout = time.Minute

// RemoteGit runs git -C dir with args for a command that talks to a remote — a
// fetch or a push — and returns its combined output. One machine runs every
// sync and journal cycle in a single loop, so a remote that hangs or asks for
// credentials would stall the store's sync and every project's landings: the
// command never prompts, is killed at remoteGitTimeout or when ctx ends, and
// stops waiting on a transport child still holding its output soon after. The
// error from a command killed that way wraps the context's: one that ran out
// its time is context.DeadlineExceeded.
func RemoteGit(ctx context.Context, dir string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, remoteGitTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("%w (%w)", ctx.Err(), err)
	}
	return out, err
}

// A ref carries an optional single `project/` prefix: the central store
// namespaces every ID it hands an agent, so `[warp/dashboard-foo-65c0]` is the
// form most refs take in a commit subject. Bare IDs still match — the two
// forms name the same ticket, and ResolveRef reconciles them. The prefix is a
// project name or the reserved Root namespace, the one name that starts with
// an underscore: a commit naming a Root ticket is journalled as what it said
// and refused by the auto-close, not silently unmatched.
var (
	refBody            = `((?:(?:` + regexp.QuoteMeta(project.RootNamespace) + `|[A-Za-z0-9][A-Za-z0-9_-]*)/)?[A-Za-z0-9][A-Za-z0-9_-]*)`
	refPattern         = regexp.MustCompile(`\[` + refBody + `\]`)
	closePrefixPattern = regexp.MustCompile(`(?i)\b(?:closes|fixes)\s*:?\s*`)
	leadingRefPattern  = regexp.MustCompile(`^\[` + refBody + `\]`)
)

// ExtractTicketActions parses a commit message and returns a map of ticket ID
// to action. Bracket refs [ticket-id] produce action "ref". Closes:/Fixes:
// prefixes followed by bracket refs produce action "close".
func ExtractTicketActions(message string) map[string]string {
	actions := map[string]string{}
	for _, loc := range closePrefixPattern.FindAllStringIndex(message, -1) {
		for _, ticketID := range extractBracketList(message[loc[1]:]) {
			actions[ticketID] = "close"
		}
	}
	for _, match := range refPattern.FindAllStringSubmatch(message, -1) {
		if len(match) > 1 {
			if _, ok := actions[match[1]]; !ok {
				actions[match[1]] = "ref"
			}
		}
	}
	return actions
}

// ResolveRef reduces a ref naming projectName to its bare ID, and leaves any
// other ref alone. A project's journal file and its store are both scoped to
// that one project, and every entry written before namespaced IDs existed is
// bare, so keying the two forms apart would split one ticket's history in two.
// A ref carrying another project's namespace passes through — a project-scoped
// store cannot resolve it.
//
// Every writer of a journal entry goes through this: the watch cycle and
// `tk recompute`, which rebuilds the same file from the same extraction.
func ResolveRef(projectName, ref string) string {
	if ns, bare := ticket.ParseNamespacedID(ref); ns == projectName {
		return bare
	}
	return ref
}

// ResolveActions keys one commit's extracted actions by the ID each is
// journalled under. It collapses the two forms of one ticket, since a single
// commit can carry both — `[project/foo-1234] Closes: [foo-1234]` — and two
// entries for one commit and ticket would disagree about the action. A close
// outranks a plain ref, as it already does per ref in ExtractTicketActions.
func ResolveActions(projectName string, actions map[string]string) map[string]string {
	resolved := make(map[string]string, len(actions))
	for ref, action := range actions {
		ticketID := ResolveRef(projectName, ref)
		if resolved[ticketID] != "close" {
			resolved[ticketID] = action
		}
	}
	return resolved
}

// extractBracketList extracts consecutive bracket-enclosed IDs from the start of input.
func extractBracketList(input string) []string {
	var ids []string
	rest := input
	for {
		rest = strings.TrimLeft(rest, " \t,")
		match := leadingRefPattern.FindStringSubmatch(rest)
		if len(match) < 2 {
			break
		}
		ids = append(ids, match[1])
		rest = rest[len(match[0]):]
	}
	return ids
}

// GetDiffStats runs git diff-tree --numstat for a commit and returns changed
// files, total lines added, total lines removed, and the branch name.
func GetDiffStats(repoPath, sha string) (files []string, added, removed int, branch string, err error) {
	out, err := exec.Command("git", "-C", repoPath, "diff-tree", "--numstat", "--root", "-r", sha).Output()
	if err != nil {
		return nil, 0, 0, "", err
	}
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		parts := strings.SplitN(line, "\t", 3)
		if len(parts) != 3 {
			continue
		}
		a, _ := strconv.Atoi(parts[0])
		r, _ := strconv.Atoi(parts[1])
		added += a
		removed += r
		if parts[2] != "" {
			files = append(files, parts[2])
		}
	}
	branch = ResolveStableBranchName(repoPath, sha)
	return files, added, removed, branch, nil
}

// ResolveStableBranchName returns a single stable branch label for a commit.
// Returns empty string if the commit belongs to zero or multiple branches.
func ResolveStableBranchName(repoPath, sha string) string {
	local := listContainingRefs(repoPath, sha, "refs/heads")
	if len(local) == 1 {
		return local[0]
	}
	if len(local) > 1 {
		return ""
	}
	remote := listContainingRefs(repoPath, sha, "refs/remotes")
	var filtered []string
	for _, name := range remote {
		if !strings.HasSuffix(name, "/HEAD") {
			filtered = append(filtered, name)
		}
	}
	if len(filtered) == 1 {
		return filtered[0]
	}
	return ""
}

func listContainingRefs(repoPath, sha, refPrefix string) []string {
	out, err := exec.Command(
		"git", "-C", repoPath,
		"for-each-ref", "--format=%(refname:short)", "--contains", sha, refPrefix,
	).Output()
	if err != nil {
		return nil
	}
	seen := map[string]struct{}{}
	var refs []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		name := strings.TrimSpace(line)
		if name == "" {
			continue
		}
		if _, ok := seen[name]; ok {
			continue
		}
		seen[name] = struct{}{}
		refs = append(refs, name)
	}
	sort.Strings(refs)
	return refs
}

// GetParentCommitTS returns the author date of the parent commit (sha^),
// used as a work_started proxy. Returns empty string on any error.
func GetParentCommitTS(repoPath, sha string) string {
	out, err := exec.Command("git", "-C", repoPath, "log", "-1", "--pretty=format:%aI", sha+"^").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// IsLiveCommit returns true if the commit timestamp is within the last 60 seconds.
func IsLiveCommit(ts string) bool {
	t, err := time.Parse(time.RFC3339, ts)
	if err != nil {
		return false
	}
	return time.Since(t) < 60*time.Second
}

// WorkDurationSeconds computes the duration in seconds between two RFC3339 timestamps.
// Returns 0 if either is empty or unparseable.
func WorkDurationSeconds(started, ended string) int {
	if started == "" || ended == "" {
		return 0
	}
	s, err := time.Parse(time.RFC3339, started)
	if err != nil {
		return 0
	}
	e, err := time.Parse(time.RFC3339, ended)
	if err != nil {
		return 0
	}
	d := int(e.Sub(s).Seconds())
	if d < 0 {
		return 0
	}
	return d
}
