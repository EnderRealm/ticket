package ticket

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/EnderRealm/ticket/v8/internal/project"
)

// Criterion is one acceptance criterion, optionally carrying a verify command,
// a mark that a person checks it, or the retired claim that no command can
// exist for it.
//
// Test and TestText are two fields rather than one, as are Unverifiable and
// UnverifiableReason, because a line with no text still carries its mark: an
// empty text must stay distinguishable from a criterion carrying no such line
// at all, which a single string field would collapse.
type Criterion struct {
	Text               string
	Command            string // empty = no command
	Test               bool   // a "test:" line was present
	TestText           string // what to look at, from that line; may be empty
	Unverifiable       bool   // an "unverifiable:" line was present
	UnverifiableReason string // the prose from that line; may be empty
}

// CriterionKind is who or what decides a criterion.
type CriterionKind string

const (
	// CriterionVerify is checked by running its command.
	CriterionVerify CriterionKind = "verify"
	// CriterionTest is checked by a person on the real build.
	CriterionTest CriterionKind = "test"
	// CriterionJudged is judged by the run's review and its tests.
	CriterionJudged CriterionKind = "judged"
)

// Kind reports who or what decides the criterion. A test line outranks a verify
// line on the same criterion: a command that did not run is reported, while a
// person who was never asked is not. An unverifiable line decides nothing.
func (c Criterion) Kind() CriterionKind {
	switch {
	case c.Test:
		return CriterionTest
	case c.Command != "":
		return CriterionVerify
	}
	return CriterionJudged
}

// VerifyStatus is the outcome of checking a single criterion.
type VerifyStatus string

const (
	VerifyPass       VerifyStatus = "pass"
	VerifyFail       VerifyStatus = "fail"
	VerifyRefused    VerifyStatus = "refused"
	VerifyUnverified VerifyStatus = "unverified"
	// VerifyWaiting is a criterion a person checks: nothing was run for it and
	// no run will decide it.
	VerifyWaiting VerifyStatus = "waiting"
	// VerifyRunnable is CheckVerify's answer for a command no refusal applies
	// to. RunVerify never reports it: a command that is run passes or fails.
	VerifyRunnable VerifyStatus = "runnable"
)

// VerifyResult pairs a criterion with the outcome of running its command. A
// refused command never ran: its Output carries the refusal, not command output.
// Criterion holds the sanitized text, command, test text and unverifiable
// reason — RunVerify strips control characters once, so every consumer can
// print it as-is; the raw command is what was tokenized and execed.
type VerifyResult struct {
	Criterion Criterion
	Status    VerifyStatus
	ExitCode  int    // meaningful for pass/fail
	Output    string // combined stdout+stderr, trimmed and capped, then tk's own notes
	// FullOutput is a failed command's whole combined output, uncut and raw, so
	// a caller can keep what the cap on Output drops. Empty for every other
	// status.
	FullOutput string
	// Argv is CheckVerify's answer for a runnable criterion: the full argv a
	// run would exec, launcher prefix included, sanitized like the command.
	Argv []string
}

// verifyPrefix marks a criterion's check command on a continuation line.
const verifyPrefix = "verify:"

// testPrefix marks, on a continuation line, a criterion a person checks, with
// what to look at. The text is an instruction to that person and is carried as
// data only: like an unverifiable reason it is never tokenized or execed.
const testPrefix = "test:"

// unverifiablePrefix marks, on a continuation line, a criterion for which no
// runnable command can exist, with the reason it cannot. The line is retired —
// a criterion with no line at all is judged by the run — and is still read, so
// a ticket carrying one needs no rewrite and keeps its reason. It is carried as
// data only: the reason is prose from the same untrusted body a verify command
// comes from, with no allow-list behind it, so it is never tokenized or execed.
const unverifiablePrefix = "unverifiable:"

// maxVerifyOutput caps captured output per criterion so a chatty command can't
// blow up the reported results.
const maxVerifyOutput = 4096

// verifyWaitDelay bounds how long a command's I/O is waited on after its
// context expires. Without it a grandchild holding the output pipe keeps Wait
// blocked and the timeout is only advisory.
const verifyWaitDelay = 5 * time.Second

// launcherKillGrace is how long a command run under a launcher has between
// the SIGTERM sent to the launcher's process group and the SIGKILL that
// follows. It sits inside verifyWaitDelay so the SIGKILL lands before exec
// stops waiting on the launcher and closes its pipes.
const launcherKillGrace = 2 * time.Second

// contextProbeTimeout bounds the context probe. It reads a few values and
// starts one ps per parent, so a probe still running after this is stuck.
const contextProbeTimeout = 5 * time.Second

// contextProbe is the /bin/sh script that measures what a run's commands
// execute under. It is tk's own constant, never ticket content, so like dir and
// the launcher it is not screened by the allow-list. It runs in a child, not in
// tk: the Go runtime raises its own soft RLIMIT_NOFILE at startup and restores
// the original only for the children it execs, so tk reading its own limits
// would misreport the very limit a child runs under. It is POSIX sh, for
// macOS's bash-as-sh and Linux's dash alike; a limit this shell's ulimit does
// not take reads unknown. dash spells the process limit -p rather than -u, so
// nproc falls back to -p; bash's -p is the pipe size, but bash takes -u and
// never reaches the fallback. The parent chain is read by command name alone,
// because arguments can carry secrets. A controlling terminal is one /dev/tty
// opens on, read in a subshell because a failed redirection exits dash.
const contextProbe = `set -f
PATH=/bin:/usr/bin
lim() { ulimit "$1" "-$2" 2>/dev/null || { [ "$2" = u ] && ulimit "$1" -p 2>/dev/null; }; }
for pair in c:core d:data f:fsize l:memlock m:rss n:nofile s:stack t:cpu u:nproc v:as; do
	l=${pair%%:*}
	soft=$(lim -S "$l") || soft=unknown
	hard=$(lim -H "$l") || hard=unknown
	printf 'limit %s %s %s\n' "${pair#*:}" "$soft" "$hard"
done
pid=$PPID
i=0
while [ "$i" -lt 16 ] && [ "$pid" -gt 0 ] 2>/dev/null; do
	line=$(ps -o ppid= -o comm= -p "$pid" 2>/dev/null) || break
	set -- $line
	[ $# -ge 2 ] || break
	ppid=$1
	shift
	printf 'parent %s %s\n' "$pid" "$*"
	pid=$ppid
	i=$((i + 1))
done
if (true </dev/tty) 2>/dev/null; then echo 'tty yes'; else echo 'tty no'; fi
printf 'dir %s\n' "$(pwd -P)"
`

// DefaultVerifyTimeout bounds a single criterion command when the project sets
// no verify_timeout; an overrun is reported as a failure. It is the only place
// the default is defined — internal/project reports an unset bound as 0 rather
// than restating the number, because it cannot import this package.
const DefaultVerifyTimeout = 120 * time.Second

// VerifyPolicy carries the machine-local controls a verify run answers to.
// Neither control may come from the ticket, the synced store or a caller's
// argument: both decide what runs as the machine owner, and ticket bodies
// replicate over the shared store's git remote.
type VerifyPolicy struct {
	// Allow is the argv[0] allow-list. A command whose program is not an exact
	// match is refused without running.
	Allow []string
	// AllowErr is the reason that allow-list could not be read, if any: Allow is
	// then empty, everything is refused, and the refusal names the cause rather
	// than claiming the user left the program off a list they never got to write.
	AllowErr error
	// Timeout is the project's per-command bound; non-positive means
	// DefaultVerifyTimeout.
	Timeout time.Duration
	// TimeoutErr is the reason that bound could not be read. When set, every
	// command is refused naming it — a bound that does not parse must not
	// silently restore the default, which is the bound the project changed away
	// from.
	TimeoutErr error
}

// AcceptanceCriteria returns the text of the body's acceptance criteria
// section: the same section BodySections returns and ticket_show reports as
// acceptance_criteria, so the criterion index a consumer takes from there is
// the one `tk verify --criterion <n>` runs. BodySections owns the split; a
// second scan here is how the two came to disagree.
func AcceptanceCriteria(body string) string {
	_, _, acceptance, _ := BodySections(body)
	return acceptance
}

// ParseCriteria extracts criteria from an acceptance-criteria section. A
// top-level "- " bullet starts a criterion; a following line indented by at
// least two spaces and reading "verify: <command>" attaches that command to it,
// one reading "test: <what to look at>" marks it as checked by a person, and
// one reading "unverifiable: <reason>" records the retired claim and its
// reason. The first line of each kind wins — later ones under the same bullet
// are ignored, as is any of them with no preceding bullet. An empty verify line
// is not a command, so it leaves the slot open for a later non-empty one; an
// empty test or unverifiable line still consumes the slot, because the mark is
// the line's presence rather than its text. The three are independent: a
// criterion keeps every line it carries, and Kind decides between them. A
// verify line whose command itself opens with "unverifiable:" is read as that
// unverifiable line, on the same terms, and is not a command. Bullets with no
// text are skipped.
func ParseCriteria(section string) []Criterion {
	var criteria []Criterion
	for _, line := range strings.Split(section, "\n") {
		trimmed := strings.TrimSpace(line)
		// "verify: unverifiable: <reason>" nests the claim inside a verify line.
		// Its first token names no program, so tokenizing it would only ever be
		// refused; the line states the claim, and that is how it is read.
		if strings.HasPrefix(trimmed, verifyPrefix) {
			if rest := strings.TrimSpace(trimmed[len(verifyPrefix):]); strings.HasPrefix(rest, unverifiablePrefix) {
				trimmed = rest
			}
		}
		switch {
		case strings.HasPrefix(line, "- "):
			text := strings.TrimSpace(strings.TrimPrefix(trimmed, "-"))
			if text != "" {
				criteria = append(criteria, Criterion{Text: text})
			}
		case strings.HasPrefix(line, "  ") && strings.HasPrefix(trimmed, verifyPrefix):
			if len(criteria) == 0 || criteria[len(criteria)-1].Command != "" {
				continue
			}
			criteria[len(criteria)-1].Command = strings.TrimSpace(trimmed[len(verifyPrefix):])
		case strings.HasPrefix(line, "  ") && strings.HasPrefix(trimmed, testPrefix):
			if len(criteria) == 0 || criteria[len(criteria)-1].Test {
				continue
			}
			criteria[len(criteria)-1].Test = true
			criteria[len(criteria)-1].TestText = strings.TrimSpace(trimmed[len(testPrefix):])
		case strings.HasPrefix(line, "  ") && strings.HasPrefix(trimmed, unverifiablePrefix):
			// Unlike an empty verify line, which leaves the slot open for a later
			// non-empty one because an empty command is not runnable, an empty
			// unverifiable line consumes the slot: the claim is the line's
			// presence, and an empty reason is still the claim.
			if len(criteria) == 0 || criteria[len(criteria)-1].Unverifiable {
				continue
			}
			criteria[len(criteria)-1].Unverifiable = true
			criteria[len(criteria)-1].UnverifiableReason = strings.TrimSpace(trimmed[len(unverifiablePrefix):])
		}
	}
	return criteria
}

// CriteriaIdentity is the identity of a parsed acceptance contract: a sha256
// over every criterion's text, command, unverifiable claim and reason, and its
// test line if it carries one, in order, as ParseCriteria produced them. A
// criterion with no test line contributes the bytes it did before that line
// existed, so an identity already recorded or handed out still matches.
// Whitespace and markdown ParseCriteria already discards do not move it; any
// change to what would run, or to what a criterion says, does. A caller that
// read the criteria through ticket_criteria hands the identity back to
// ticket_verify so the run is refused if the contract moved in between, and the
// recorded result names which contract was verified. Each field is
// length-prefixed so two contracts cannot serialize to the same bytes by
// sharing a boundary.
func CriteriaIdentity(criteria []Criterion) string {
	h := sha256.New()
	for _, c := range criteria {
		fmt.Fprintf(h, "%d:%s\n%d:%s\n%t\n%d:%s\n", len(c.Text), c.Text, len(c.Command), c.Command,
			c.Unverifiable, len(c.UnverifiableReason), c.UnverifiableReason)
		if c.Test {
			fmt.Fprintf(h, "test %d:%s\n", len(c.TestText), c.TestText)
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// UnparsedAcceptance reports whether body has a non-blank acceptance section
// from which ParseCriteria extracts no criteria — a numbered list, `*` or `+`
// bullets, indented bullets or plain prose. Such a section reads as a captured
// contract in ticket_show, yet `tk verify` and ticket_verify find nothing in
// it. Exclusive with EmptyAcceptance by construction: BodySections trims the
// section, so a whitespace-only one is empty rather than unparsed.
func UnparsedAcceptance(body string) bool {
	section := AcceptanceCriteria(body)
	return section != "" && len(ParseCriteria(section)) == 0
}

// UnparsedAcceptanceWarning is the one phrasing for a section
// UnparsedAcceptance reports, said the same way by `tk create`, `tk edit`,
// ticket_create and ticket_edit. One phrasing reaches both the CLI and MCP
// surfaces, so the remedy names ticket_edit and the section itself.
func UnparsedAcceptanceWarning(id string) string {
	return fmt.Sprintf("ticket %s has an acceptance section but no criteria parse from it: only a line starting with `- ` in the first column starts a criterion, "+
		"so a numbered list, `*` or `+` bullets and indented bullets yield none, and verify will report that the ticket has no acceptance criteria. "+
		"Rewrite each criterion as a `- ` bullet, with its `verify: <command>` or `test: <what to look at>` line, if it has one, indented beneath it — "+
		"with ticket_edit on %s and an `acceptance` argument, or by editing that ticket's `## Acceptance Criteria` section.",
		id, id)
}

// ShellSyntaxCommand is a verify command carrying shell syntax outside quotes,
// with the constructs found in it.
type ShellSyntaxCommand struct {
	Command    string
	Constructs []string
}

// ShellSyntaxCriteria returns every verify command in body's acceptance
// criteria that carries shell-only syntax outside quotes. RunVerify execs a
// command as argv with no shell, so such a line is either refused on its first
// word or run with the syntax as literal arguments; reporting it when it is
// written is the only point at which the author still holds its intent. Command
// is sanitized because it is untrusted markdown both the CLI and the MCP
// response print.
func ShellSyntaxCriteria(body string) []ShellSyntaxCommand {
	var found []ShellSyntaxCommand
	for _, c := range ParseCriteria(AcceptanceCriteria(body)) {
		if c.Command == "" {
			continue
		}
		if constructs := shellConstructs(c.Command); len(constructs) > 0 {
			found = append(found, ShellSyntaxCommand{Command: SanitizeControl(c.Command), Constructs: constructs})
		}
	}
	return found
}

// shellSyntaxRemedy is the rewrite a shell-form verify line needs, shared by
// the create/edit warning and the verify-time refusal so both name one fix.
const shellSyntaxRemedy = "Rewrite such a line as one program invocation with its arguments, quote the text if it is meant as a literal argument, " +
	"or move the shell logic into a script or a quoted `bash -c '…'` whose program is in verify_allow."

// ShellSyntaxWarning is the one phrasing for commands ShellSyntaxCriteria
// found, said the same way by `tk create`, `tk edit`, ticket_create and
// ticket_edit. Empty found means no warning, so a caller can assign the result
// unconditionally. It names the remedy on the same terms
// UnparsedAcceptanceWarning does.
func ShellSyntaxWarning(id string, found []ShellSyntaxCommand) string {
	if len(found) == 0 {
		return ""
	}
	named := make([]string, len(found))
	for i, f := range found {
		named[i] = fmt.Sprintf("%q (%s)", f.Command, formatConstructs(f.Constructs))
	}
	return fmt.Sprintf("ticket %s has verify commands carrying shell syntax outside quotes: %s. "+
		"verify runs each command as argv with no shell, so that syntax is passed to the program as literal arguments and the check does not run as written. "+
		"%s Do so with ticket_edit on %s and an `acceptance` argument, or by editing that ticket's `## Acceptance Criteria` section.",
		id, strings.Join(named, ", "), shellSyntaxRemedy, id)
}

// TwoMarkerCriteria returns the text of every acceptance criterion in body that
// carries both a verify command and a test line. A criterion carries at most
// one of the two: the test line decides its kind, so the command beside it
// never runs. Text is sanitized because it is untrusted markdown both the CLI
// and the MCP response print.
func TwoMarkerCriteria(body string) []string {
	var found []string
	for _, c := range ParseCriteria(AcceptanceCriteria(body)) {
		if c.Command != "" && c.Test {
			found = append(found, SanitizeControl(c.Text))
		}
	}
	return found
}

// TwoMarkersWarning is the one phrasing for criteria TwoMarkerCriteria found,
// said the same way by `tk create`, `tk edit`, ticket_create and ticket_edit.
// Empty found means no warning, so a caller can assign the result
// unconditionally. It names the remedy on the same terms
// UnparsedAcceptanceWarning does.
func TwoMarkersWarning(id string, found []string) string {
	if len(found) == 0 {
		return ""
	}
	quoted := make([]string, len(found))
	for i, text := range found {
		quoted[i] = fmt.Sprintf("%q", text)
	}
	return fmt.Sprintf("ticket %s has acceptance criteria carrying both a `verify:` and a `test:` line: %s. "+
		"A criterion carries at most one of them; the `test:` line wins, so it waits on a person and verify does not run its command. "+
		"Remove one of the two lines, or split it into two criteria — "+
		"with ticket_edit on %s and an `acceptance` argument, or by editing that ticket's `## Acceptance Criteria` section.",
		id, strings.Join(quoted, ", "), id)
}

// CriteriaReport is a ticket's parsed acceptance contract, shared by
// `tk criteria --json` and the ticket_criteria MCP tool. AcceptanceID is the
// CriteriaIdentity of the criteria listed.
type CriteriaReport struct {
	ID           string          `json:"id"`
	AcceptanceID string          `json:"acceptance_id"`
	Criteria     []CriterionJSON `json:"criteria"`
}

// CriterionJSON is the wire form of a single criterion. Index is 1-based, the
// index `tk verify --criterion` takes.
type CriterionJSON struct {
	Index              int           `json:"index"`
	Text               string        `json:"text"`
	Kind               CriterionKind `json:"kind"`
	Command            string        `json:"command,omitempty"`
	Test               string        `json:"test,omitempty"`
	Unverifiable       bool          `json:"unverifiable"`
	UnverifiableReason string        `json:"unverifiable_reason,omitempty"`
}

// NewCriteriaReport builds the report for a parsed contract, with every string
// read off the ticket sanitized.
func NewCriteriaReport(id string, criteria []Criterion) CriteriaReport {
	report := CriteriaReport{ID: id, AcceptanceID: CriteriaIdentity(criteria), Criteria: []CriterionJSON{}}
	for i, c := range criteria {
		report.Criteria = append(report.Criteria, CriterionJSON{
			Index:              i + 1,
			Text:               SanitizeControl(c.Text),
			Kind:               c.Kind(),
			Command:            SanitizeControl(c.Command),
			Test:               SanitizeControl(c.TestText),
			Unverifiable:       c.Unverifiable,
			UnverifiableReason: SanitizeControl(c.UnverifiableReason),
		})
	}
	return report
}

// RunVerify executes the criteria's commands in dir, sequentially and in
// criterion order, each bounded by policy's timeout and by ctx. Criteria without
// commands yield unverified results, and a criterion a person checks yields a
// waiting one without running any command it also carries. An unusable dir is a
// single error rather than a failure per criterion.
//
// Commands that tokenize to the same argv run once per call, at the first
// criterion naming them, and every criterion naming them gets that run's
// result: dir, launcher and policy are the same for the whole call, so a repeat
// would grade the same tree again. Nothing is kept between calls.
//
// A verify command is attacker-reachable content — ticket bodies are written by
// agents and replicate across machines over the shared store's git remote — so
// it is never handed to a shell. It is tokenized without expansion and execed
// as argv, and runs only if argv[0] exactly matches an entry in policy.Allow;
// everything else is refused without running. Policy must come from
// machine-local config, never from the ticket, the synced store or a caller's
// argument, and a policy whose controls could not be read refuses everything
// naming the cause.
//
// A criterion's text, command, test text and unverifiable reason are stripped
// of control characters; a command's own captured Output is deliberately left
// raw, so that the coloured output of a test runner survives to the terminal in
// the readable form the field exists for. That output comes from a program the
// machine's owner allow-listed, which is a narrower trust than the ticket
// content around it.
//
// launcher, when non-empty, is an argv prefix each command is execed through —
// `sudo -n -u <user> -H env -i …`, say — so the command runs with the
// launcher's privileges while the store and the policy stay the caller's. It is
// trusted the way dir is: it is never checked against policy.Allow, which still
// screens the criterion's own program before the prefix is prepended, so a
// launcher cannot make a refused command run. It is the caller's own argument
// and must never be read from a ticket, a tool argument or any config. On
// timeout or cancellation a launched command's process group is sent SIGTERM,
// which a launcher such as sudo relays to a command running as a user tk
// cannot signal, then SIGKILL after launcherKillGrace; an unlaunched command's
// group is sent SIGKILL at once.
//
// Before the first command that runs, the context probe is launched the same
// way — in dir, through launcher — and what it measured is returned as the
// VerifyContext, so a command that fails under one caller and passes under
// another can be compared without rebuilding either environment by hand. It is
// nil when no command ran, and a probe that fails is reported in its Error,
// never as a failure of the run.
func RunVerify(ctx context.Context, criteria []Criterion, dir string, policy VerifyPolicy, launcher []string) ([]VerifyResult, *VerifyContext, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("verify directory: %w", err)
	}
	if !info.IsDir() {
		return nil, nil, fmt.Errorf("verify directory %s is not a directory", dir)
	}

	results := make([]VerifyResult, 0, len(criteria))
	var vc *VerifyContext
	ran := map[string]VerifyResult{}
	for _, c := range criteria {
		res := VerifyResult{Criterion: c, Status: VerifyUnverified}
		switch c.Kind() {
		case CriterionTest:
			res.Status = VerifyWaiting
		case CriterionVerify:
			argv, refused, ok := screenCriterion(c, policy)
			res = refused
			if ok {
				if vc == nil {
					vc = probeContext(ctx, dir, launcher)
				}
				// Quoted, so token boundaries stay part of the key.
				key := fmt.Sprintf("%q", argv)
				shared, done := ran[key]
				if !done {
					shared = runCriterion(ctx, c, argv, dir, policy, launcher)
					ran[key] = shared
				}
				res = shared
				res.Criterion = c
			}
		}
		results = append(results, sanitizeResult(res))
	}
	return results, vc, nil
}

// VerifyContext is what a run's commands executed under, as the context probe
// measured it from a child launched the way each command is. Limits are as
// /bin/sh's ulimit prints them — unlimited, or a count in that shell's unit for
// the resource — and unknown where that shell does not report one. Parents
// runs from the commands' parent, which is tk or the launcher, up toward pid 1.
// ControllingTerminal is absent when the probe could not tell. Error is why the
// probe failed, alongside whatever it did read.
type VerifyContext struct {
	Dir                 string          `json:"dir,omitempty"`
	Limits              []VerifyLimit   `json:"limits,omitempty"`
	Parents             []VerifyProcess `json:"parents,omitempty"`
	ControllingTerminal *bool           `json:"controlling_terminal,omitempty"`
	Error               string          `json:"error,omitempty"`
}

// VerifyLimit is one resource limit, by its RLIMIT name in lower case.
type VerifyLimit struct {
	Name string `json:"name"`
	Soft string `json:"soft"`
	Hard string `json:"hard"`
}

// VerifyProcess is one ancestor of a run's commands, by its command name.
type VerifyProcess struct {
	PID     int    `json:"pid"`
	Command string `json:"command"`
}

// probeContext runs contextProbe in dir through launcher, within ctx and
// contextProbeTimeout, and reads what it printed.
func probeContext(ctx context.Context, dir string, launcher []string) *VerifyContext {
	ctx, cancel := context.WithTimeout(ctx, contextProbeTimeout)
	defer cancel()
	out, err := launch(ctx, dir, launcher, []string{"/bin/sh", "-c", contextProbe})
	vc := parseVerifyContext(string(out))
	if err != nil {
		vc.Error = "context probe: " + err.Error()
		if s := strings.TrimSpace(string(out)); s != "" {
			vc.Error += "\n" + SanitizeControl(capOutputTail(s))
		}
	}
	return vc
}

// parseVerifyContext reads contextProbe's lines. A line it does not recognise,
// such as a launcher's own message, is skipped. Every value is stripped of
// control characters: a process's command name is whatever that process chose.
func parseVerifyContext(out string) *VerifyContext {
	vc := &VerifyContext{}
	for _, line := range strings.Split(out, "\n") {
		kind, rest, _ := strings.Cut(line, " ")
		switch kind {
		case "limit":
			if f := strings.Fields(rest); len(f) == 3 {
				vc.Limits = append(vc.Limits, VerifyLimit{Name: SanitizeControl(f[0]), Soft: SanitizeControl(f[1]), Hard: SanitizeControl(f[2])})
			}
		case "parent":
			pid, command, _ := strings.Cut(rest, " ")
			if n, err := strconv.Atoi(pid); err == nil {
				vc.Parents = append(vc.Parents, VerifyProcess{PID: n, Command: SanitizeControl(command)})
			}
		case "tty":
			if rest == "yes" || rest == "no" {
				has := rest == "yes"
				vc.ControllingTerminal = &has
			}
		case "dir":
			vc.Dir = SanitizeControl(rest)
		}
	}
	return vc
}

// CheckVerify reports, for each criterion, what RunVerify would decide before
// running it: refused, unverified or waiting with the output a run gives, or
// VerifyRunnable. It executes nothing and needs no directory. The decision is
// screenCriterion's, the same function runCriterion consults, so runnable here
// means a run would not refuse the command. A runnable result's Argv is what
// RunVerify with the same launcher would exec.
func CheckVerify(criteria []Criterion, policy VerifyPolicy, launcher []string) []VerifyResult {
	results := make([]VerifyResult, 0, len(criteria))
	for _, c := range criteria {
		res := VerifyResult{Criterion: c, Status: VerifyUnverified}
		switch c.Kind() {
		case CriterionTest:
			res.Status = VerifyWaiting
		case CriterionVerify:
			argv, refused, ok := screenCriterion(c, policy)
			res = refused
			if ok {
				res = VerifyResult{Criterion: c, Status: VerifyRunnable, Argv: launchArgv(launcher, argv)}
			}
		}
		results = append(results, sanitizeResult(res))
	}
	return results
}

// sanitizeResult strips control characters from a result's criterion. Its
// text, command, test text and unverifiable reason are all untrusted markdown
// that every consumer prints; sanitizing where the result is produced keeps
// each print site from having to remember to.
func sanitizeResult(res VerifyResult) VerifyResult {
	res.Criterion.Text = SanitizeControl(res.Criterion.Text)
	res.Criterion.Command = SanitizeControl(res.Criterion.Command)
	res.Criterion.TestText = SanitizeControl(res.Criterion.TestText)
	res.Criterion.UnverifiableReason = SanitizeControl(res.Criterion.UnverifiableReason)
	if res.Argv != nil {
		argv := make([]string, len(res.Argv))
		for i, a := range res.Argv {
			argv[i] = SanitizeControl(a)
		}
		res.Argv = argv
	}
	return res
}

// tokenizeCommand splits a verify command into argv on whitespace, honouring
// single and double quotes so a quoted argument such as -run 'TestA|TestB'
// survives whole. Nothing is expanded: variables, globs, backslash escapes, ~
// and every shell metacharacter stay literal, because the result is execed
// directly rather than interpreted.
func tokenizeCommand(s string) ([]string, error) {
	var argv []string
	var cur strings.Builder
	var quote rune
	started := false

	for _, r := range s {
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
				continue
			}
			cur.WriteRune(r)
		case r == '\'' || r == '"':
			quote = r
			started = true
		case unicode.IsSpace(r):
			if started {
				argv = append(argv, cur.String())
				cur.Reset()
				started = false
			}
		default:
			cur.WriteRune(r)
			started = true
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("unterminated %c quote", quote)
	}
	if started {
		argv = append(argv, cur.String())
	}
	return argv, nil
}

// shellConstructOrder is the order shellConstructs reports in, so a warning
// and a refusal naming the same command name its constructs the same way.
var shellConstructOrder = []string{"&&", "||", "|", ";", "$(", "!", "~"}

// shellConstructs returns the shell-only syntax in command that sits outside
// quotes, de-duplicated and in shellConstructOrder. It scans with exactly
// tokenizeCommand's semantics — single and double quotes group, nothing else is
// special — so syntax inside a quoted `bash -c '…'` argument, which a shell the
// program itself starts will interpret, is not reported. Everything reported is
// passed to the program as a literal argument, because no shell runs the
// command. `~` counts only at the start of a token, where a shell would read
// it as home. `!` counts only as a token of its own in command position — the
// first token, or the first after `&&`, `||`, `|` or `;` — where a shell would
// read it as negation; elsewhere it is an argument a program such as `test`,
// `[` or `find` takes literally and handles itself, so the line runs as
// written.
func shellConstructs(command string) []string {
	found := map[string]bool{}
	runes := []rune(command)
	var quote rune
	// tokenLen counts the runes of the current token, quote characters
	// included, so a quoted '!' is two or more and never read as negation.
	tokenLen := 0
	tokenBang := false
	// commandStart reports that the current token is in command position;
	// sepLast that the last unquoted rune of the token was a separator, so the
	// next token starts a command.
	commandStart, sepLast := true, false
	endToken := func() {
		if tokenLen == 0 {
			return
		}
		if tokenLen == 1 && tokenBang && commandStart {
			found["!"] = true
		}
		commandStart = sepLast
		tokenLen, tokenBang, sepLast = 0, false, false
	}

	for i := 0; i < len(runes); i++ {
		r := runes[i]
		switch {
		case quote != 0:
			if r == quote {
				quote = 0
			}
			continue
		case r == '\'' || r == '"':
			quote = r
			tokenLen++
			sepLast = false
			continue
		case unicode.IsSpace(r):
			endToken()
			continue
		}

		next := rune(0)
		if i+1 < len(runes) {
			next = runes[i+1]
		}
		sepLast = false
		switch {
		case r == '&' && next == '&':
			found["&&"] = true
			i++
			tokenLen++
			sepLast = true
		case r == '|' && next == '|':
			found["||"] = true
			i++
			tokenLen++
			sepLast = true
		case r == '|':
			found["|"] = true
			sepLast = true
		case r == ';':
			found[";"] = true
			sepLast = true
		case r == '$' && next == '(':
			found["$("] = true
			i++
			tokenLen++
		case r == '~' && tokenLen == 0:
			found["~"] = true
		case r == '!' && tokenLen == 0:
			tokenBang = true
		}
		tokenLen++
	}
	endToken()

	var constructs []string
	for _, c := range shellConstructOrder {
		if found[c] {
			constructs = append(constructs, c)
		}
	}
	return constructs
}

// formatConstructs renders constructs as a backticked, comma-separated list.
// They are fixed strings from shellConstructOrder, never ticket content.
func formatConstructs(constructs []string) string {
	quoted := make([]string, len(constructs))
	for i, c := range constructs {
		quoted[i] = "`" + c + "`"
	}
	return strings.Join(quoted, ", ")
}

// allowedCommand reports whether argv0 is permitted. Comparison is exact
// string equality, not basename matching: an entry of "go" must not admit
// /tmp/evil/go.
func allowedCommand(argv0 string, allow []string) bool {
	for _, a := range allow {
		if argv0 == a {
			return true
		}
	}
	return false
}

// refusal explains why a command did not run and how to permit it. The command
// itself comes last: it is a whole markdown line of untrusted content, and
// capOutput must not be able to cut off the remedy to fit it. The config path is
// spelled out rather than threaded in as a parameter; it must track
// internal/project.ConfigPath, which this package deliberately does not import —
// the core library stays free of machine config resolution.
func refusal(command, argv0 string, allowErr error) string {
	// A first token ending in ":" is a label such as "manual:", not a program;
	// advising it onto the allow-list would have tk try to exec it.
	if allowErr == nil && strings.HasSuffix(argv0, ":") {
		return capOutput(fmt.Sprintf("refused: %q is not a program, so this criterion's command did not run.\n"+
			"A verify: line takes a command. A criterion a person checks takes a `test: <what to look at>` line of its own instead, "+
			"indented under the criterion and not inside a verify line, and one judged by the run takes no line.\n"+
			"command: %s", argv0, SanitizeControl(command)))
	}
	// A line written for a shell, such as `cd x && …`, is refused on its first
	// word, but allow-listing that word would exec it with the shell syntax as
	// literal arguments; the syntax is the cause the author has to repair.
	if allowErr == nil {
		if constructs := shellConstructs(command); len(constructs) > 0 {
			return capOutput(fmt.Sprintf("refused: this criterion's command carries shell syntax outside quotes (%s), and verify runs a command as argv with no shell, "+
				"so nothing interprets it and this criterion's command did not run.\n"+
				"Adding %q to verify_allow would not make this line runnable: %q would run with that syntax as literal arguments. %s\n"+
				"command: %s", formatConstructs(constructs), argv0, argv0, shellSyntaxRemedy, SanitizeControl(command)))
		}
	}
	cause := fmt.Sprintf("refused: %q is not in verify_allow, so this criterion's command did not run.\n", argv0)
	remedy := fmt.Sprintf("To permit it, add %q to the verify_allow list in ~/.ticket/config.yaml. ", argv0)
	if allowErr != nil {
		cause = fmt.Sprintf("refused: ~/.ticket/config.yaml could not be read (%v), so no command is permitted and this criterion's command did not run.\n", allowErr)
		// Adding an entry to a file that does not parse changes nothing; the
		// cause above names where the repair goes.
		remedy = "To permit any command, repair ~/.ticket/config.yaml so it parses. "
	}
	return capOutput(cause + remedy + fmt.Sprintf("The verify_allow list is read from "+
		"machine-local config only — an entry in the shared central-store config, in the ticket, or in a tool argument is ignored.\n"+
		"command: %s", SanitizeControl(command)))
}

// timeoutRefusal explains that the project's bound could not be read and how to
// repair it. Same shape as refusal, and the same reason for the ordering: the
// command is a whole markdown line of untrusted content and must not be able to
// push the remedy past capOutput's cut.
func timeoutRefusal(command string, timeoutErr error) string {
	cause := fmt.Sprintf("refused: the project's verify_timeout could not be read (%v), so no command is permitted and this criterion's command did not run.\n", timeoutErr)
	remedy := "To permit any command, set verify_timeout under the project in ~/.ticket/config.yaml to a positive Go duration such as 300s or 5m, or remove the key. "
	return capOutput(cause + remedy + fmt.Sprintf("The verify_timeout is read from "+
		"machine-local config only — an entry in the shared central-store config, in the ticket, or in a tool argument is ignored.\n"+
		"command: %s", SanitizeControl(command)))
}

// timeoutNote names the bound a killed command ran under and where that bound
// came from. The value alone is ambiguous: a `tk serve` older than the build
// that introduced verify_timeout kills at the 120s it was compiled with, and a
// record naming only the number reads as a bound the project chose, so the
// command it killed looks like one that disagreed.
//
// The defaulted wording claims no more than VerifyPolicy carries. A run reaches
// it whenever no verify_timeout was resolved for it — which includes a project
// name that did not resolve — not only when the project sets none, and telling
// a user who did set the key that they did not would misreport in the other
// direction. A run cut short by the caller's deadline names neither: that bound
// never applied.
func timeoutNote(bound time.Duration, configured, cutByCaller bool) string {
	switch {
	case cutByCaller:
		return fmt.Sprintf("command cut short by the caller's deadline, before its %s bound was reached", bound)
	case configured:
		return fmt.Sprintf("command timed out after %s (the project's configured verify_timeout)", bound)
	}
	return fmt.Sprintf("command timed out after %s (tk's built-in default; no verify_timeout was resolved for this run)", bound)
}

// SanitizeControl replaces C0 and C1 control characters, DEL, and the Unicode
// format characters with U+FFFD. It is the shared rule for any untrusted string
// tk prints to an operator or writes into a line-oriented record. A criterion's
// text and command are the case it was written for: content that a refusal
// echoes to the operator's terminal at the one moment they are asked to judge
// it, where a raw escape sequence could repaint that output — including making a
// REFUSED line read as PASS — and a bidi control such as U+202E RIGHT-TO-LEFT
// OVERRIDE reverses what is rendered without changing what would run. `tk sync`
// applies it to the ticket filenames it names in warnings, which arrive over git
// from other machines.
//
// TAB is exempt: it carries none of that repaint risk and is ordinary inside a
// hand-written markdown bullet. Newline and carriage return are not exempt,
// because FormatVerifyRecord writes the record line by line and an embedded
// break would forge record lines that every later read replays.
func SanitizeControl(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\t' {
			return r
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || unicode.Is(unicode.Cf, r) {
			return '�'
		}
		return r
	}, s)
}

// screenCriterion decides everything about a command that is settled before it
// runs. ok reports that nothing refuses it, with argv the program and arguments
// to exec; otherwise refused is the refused or unverified result to report. It
// is the single refusal decision behind both RunVerify and CheckVerify.
func screenCriterion(c Criterion, policy VerifyPolicy) (argv []string, refused VerifyResult, ok bool) {
	argv, err := tokenizeCommand(c.Command)
	if err != nil {
		return nil, VerifyResult{
			Criterion: c,
			Status:    VerifyRefused,
			Output:    capOutput(fmt.Sprintf("refused: cannot parse this criterion's command: %v\ncommand: %s", err, SanitizeControl(c.Command))),
		}, false
	}
	// Defensive: RunVerify calls this only for a non-empty Command, but a caller
	// constructing a Criterion directly could supply one that is all whitespace.
	if len(argv) == 0 {
		return nil, VerifyResult{Criterion: c, Status: VerifyUnverified}, false
	}
	// Checked before the allow-list so a command that would be refused either
	// way names the config defect the user has to repair.
	if policy.TimeoutErr != nil {
		return nil, VerifyResult{Criterion: c, Status: VerifyRefused, Output: timeoutRefusal(c.Command, policy.TimeoutErr)}, false
	}
	if !allowedCommand(argv[0], policy.Allow) {
		return nil, VerifyResult{Criterion: c, Status: VerifyRefused, Output: refusal(c.Command, argv[0], policy.AllowErr)}, false
	}
	return argv, VerifyResult{}, true
}

// launchArgv is the argv a screened command is execed as: the launcher prefix,
// then the command. Prepending only after screenCriterion is what keeps the
// allow-list on the criterion's own program.
func launchArgv(launcher, argv []string) []string {
	return append(append([]string{}, launcher...), argv...)
}

// signalGroup sends sig to the process group led by pid, reporting a group
// that is already gone as os.ErrProcessDone, the error exec.Cmd.Cancel expects.
func signalGroup(pid int, sig syscall.Signal) error {
	if err := syscall.Kill(-pid, sig); err != nil {
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return nil
}

// launch execs argv through launcher in dir, bounded by ctx, and returns its
// combined output. It is the one way a verify child is started, so the context
// probe runs under exactly what a criterion's command does.
func launch(ctx context.Context, dir string, launcher, argv []string) ([]byte, error) {
	argv = launchArgv(launcher, argv)
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.WaitDelay = verifyWaitDelay
	// Build tools spawn children. Killing only the direct process leaves those
	// checks running after cancellation, possibly alongside the next run. The
	// supported hosts (macOS and Linux) give each verification its own group.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	// A launcher such as sudo runs the command as a user tk cannot signal, and
	// SIGKILL cannot be relayed, so a launched group gets SIGTERM first — which
	// the launcher relays — and SIGKILL only after launcherKillGrace. A process
	// that leaves the group, or that the launcher does not relay to, is out of
	// reach of both.
	var killLater *time.Timer
	cmd.Cancel = func() error {
		pid := cmd.Process.Pid
		if len(launcher) == 0 {
			return signalGroup(pid, syscall.SIGKILL)
		}
		if err := signalGroup(pid, syscall.SIGTERM); err != nil {
			return err
		}
		killLater = time.AfterFunc(launcherKillGrace, func() { signalGroup(pid, syscall.SIGKILL) })
		return nil
	}
	out, err := cmd.CombinedOutput()
	// Wait returns only after Cancel has, so killLater is settled here. A
	// launcher that exited inside the grace leaves nothing to relay to; its
	// group is killed now rather than left running. A group ID is not reused
	// while any member remains, but once the group is empty and its leader
	// reaped the ID can be recycled, so this signal — like the timer firing
	// while Wait is held on pipes by a process that left the group — could in
	// principle reach an unrelated group that took it. That window is
	// accepted.
	if killLater != nil && killLater.Stop() {
		signalGroup(cmd.Process.Pid, syscall.SIGKILL)
	}
	return out, err
}

// runCriterion runs a command screenCriterion admitted, as argv.
func runCriterion(ctx context.Context, c Criterion, argv []string, dir string, policy VerifyPolicy, launcher []string) VerifyResult {
	timeout := policy.Timeout
	if timeout <= 0 {
		timeout = DefaultVerifyTimeout
	}
	// The caller's deadline, read before the per-criterion one is layered on: a
	// context expiring from the parent still reports DeadlineExceeded, so
	// without this the note would credit the kill to a bound that never cut
	// anything. WithTimeout keeps the earlier of the two, so the derived
	// deadline equalling the caller's is exactly the case where the caller won.
	callerDeadline, hasCallerDeadline := ctx.Deadline()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	deadline, _ := ctx.Deadline()
	cutByCaller := hasCallerDeadline && callerDeadline.Equal(deadline)

	out, err := launch(ctx, dir, launcher, argv)

	// The command's own output keeps its tail, because that is where test
	// frameworks print the failures — a head cut leaves a long suite's startup
	// chatter and drops the name of the test that failed. It is capped here,
	// before the notes below are appended: a chatty suite that overran its bound
	// is the case the timeout note exists to make legible, so it must not be the
	// case that loses it. Same rule as refusal, from the other end: untrusted
	// output never gets to push a diagnostic past the cut. The notes are bounded
	// and few, so appending after the cap can only exceed it by a known amount.
	res := VerifyResult{Criterion: c, Status: VerifyPass, Output: capOutputTail(string(out))}
	if err != nil {
		res.Status = VerifyFail
		res.FullOutput = string(out)
		res.ExitCode = -1
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.Output += "\n" + err.Error()
		}
		if ctx.Err() == context.DeadlineExceeded {
			res.Output += "\n" + timeoutNote(timeout, policy.Timeout > 0, cutByCaller)
		}
		res.Output = strings.TrimSpace(res.Output)
	}
	return res
}

// capOutput trims and caps output, keeping its head and backing the cut off to
// a rune boundary so a multi-byte character can't be split. It is for tk's own
// refusals, which put the cause and remedy first and the untrusted command
// last precisely so this cut can only ever fall in the command.
func capOutput(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxVerifyOutput {
		return s
	}
	cut := maxVerifyOutput
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "\n... output truncated"
}

// capOutputTail trims and caps a command's output, keeping its last
// maxVerifyOutput bytes with the cut moved forward to a rune boundary, and
// names how many bytes it dropped from the head so a reader knows the output
// it sees is not the whole of it.
func capOutputTail(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= maxVerifyOutput {
		return s
	}
	cut := len(s) - maxVerifyOutput
	for cut < len(s) && !utf8.RuneStart(s[cut]) {
		cut++
	}
	return fmt.Sprintf("... %d bytes of output truncated from the head\n", cut) + s[cut:]
}

// ImplementationField is the extra field associating a ticket with the project
// whose repository holds its implementation, when that is not the ticket's own
// project. It names a project, never a path: verify resolves it only to a
// checkout registered on this machine (project.VerifyTarget) and refuses the
// run when it does not resolve, so ticket text selects among checkouts the
// machine owner registered and grants nothing else.
const ImplementationField = "implementation"

// VerifyProvenance is what a verify run is evidence about: the directory the
// commands actually ran in, the project that directory is a checkout of when
// the ticket names one through ImplementationField, the identity of the
// acceptance contract they were run against (CriteriaIdentity of the criteria
// that ran), and the caller's name for what was under test — a commit, a
// worktree, a run ID — if it gave one. Candidate is provenance and nothing
// more: it records what the caller said it was verifying, not that anyone
// approved it.
type VerifyProvenance struct {
	Dir            string
	Implementation string
	AcceptanceID   string
	Candidate      string
}

// maxCandidate bounds the caller-supplied candidate so it cannot swell the
// record or the report; a commit hash, a path or a run ID all fit with room.
const maxCandidate = 256

// cleanCandidate applies the record's line rule to the one caller-supplied
// string the record carries and bounds its length.
func cleanCandidate(s string) string {
	s = SanitizeControl(strings.TrimSpace(s))
	if r := []rune(s); len(r) > maxCandidate {
		s = string(r[:maxCandidate])
	}
	return s
}

// recordOutputIndent prefixes every line of a failing command's output in the
// record. The output is untrusted text replayed into the ticket body, and every
// boundary the body is parsed by — a `## ` heading, a `- ` criterion bullet, the
// notes heading and their timestamp lines — opens at column 0, so an indented
// line can forge none of them.
const recordOutputIndent = "    "

// FormatVerifyRecord renders a verify run as ticket Test Results content. The
// criterion text and command are written as RunVerify produced them, already
// stripped of control characters — the record is replayed by every later read.
// The first line's shape is fixed, with a waiting count after it only when a
// criterion waits on a person; the provenance line after it names where the
// commands ran, the implementation project when the ticket names one, which
// contract they ran against and, when the caller named one, the candidate — so
// the record says what was verified, not only how it went.
// A failing criterion's line is followed by its captured output, already capped
// to its tail, so the failure a test framework prints last is on the ticket;
// each output line is stripped of control characters and indented by
// recordOutputIndent so none of it can forge a record line or a body section.
func FormatVerifyRecord(results []VerifyResult, prov VerifyProvenance, at time.Time) string {
	counts := countVerify(results)
	var b strings.Builder
	fmt.Fprintf(&b, "verify %s: %s\n", at.UTC().Format(time.RFC3339), counts)
	fmt.Fprintf(&b, "checkout %s", SanitizeControl(prov.Dir))
	if prov.Implementation != "" {
		fmt.Fprintf(&b, "; implementation %s", SanitizeControl(prov.Implementation))
	}
	fmt.Fprintf(&b, "; acceptance %s", SanitizeControl(prov.AcceptanceID))
	if candidate := cleanCandidate(prov.Candidate); candidate != "" {
		fmt.Fprintf(&b, "; candidate %s", candidate)
	}
	b.WriteString("\n")
	for _, r := range results {
		if r.Status == VerifyUnverified {
			fmt.Fprintf(&b, "- UNVERIFIED: %s\n", r.Criterion.Text)
			continue
		}
		if r.Status == VerifyWaiting {
			fmt.Fprintf(&b, "- WAITING: %s\n", r.Criterion.Text)
			continue
		}
		// A refusal has no exit code — the command never ran, and recording it
		// as FAIL would read as a check that ran and disagreed.
		if r.Status == VerifyRefused {
			fmt.Fprintf(&b, "- REFUSED (%s): %s\n", r.Criterion.Command, r.Criterion.Text)
			continue
		}
		fmt.Fprintf(&b, "- %s (exit %d): %s\n", strings.ToUpper(string(r.Status)), r.ExitCode, r.Criterion.Text)
		if r.Status == VerifyFail && r.Output != "" {
			for _, line := range strings.Split(r.Output, "\n") {
				b.WriteString(recordOutputIndent + SanitizeControl(line) + "\n")
			}
		}
	}
	return strings.TrimSuffix(b.String(), "\n")
}

// RecordVerify writes record as the ticket's Test Results section, through
// Mutate so edits made while the commands ran survive — except an edit to the
// criteria themselves. acceptanceID is the CriteriaIdentity of the criteria
// that ran; if the body's criteria no longer hash to it the record is not
// written and the error names both identities, because a record filed under a
// contract no command was run against would read as evidence for it. Both the
// CLI and the MCP tool record through here so the two cannot disagree.
func RecordVerify(store Store, id, record, acceptanceID string) error {
	_, err := Mutate(store, id, func(t *Ticket) error {
		if now := CriteriaIdentity(ParseCriteria(AcceptanceCriteria(t.Body))); now != acceptanceID {
			return &CriteriaChangedError{ID: t.ID, Ran: acceptanceID, Now: now}
		}
		t.Body = UpdateSection(t.Body, "Test Results", record)
		return nil
	})
	return err
}

// CriteriaChangedError is RecordVerify's refusal of a record whose criteria
// are no longer the ticket's: Ran is the acceptance identity the results were
// produced against, Now the one the ticket holds.
type CriteriaChangedError struct {
	ID, Ran, Now string
}

func (e *CriteriaChangedError) Error() string {
	return fmt.Sprintf("acceptance criteria of %s changed during verification (ran %s, ticket now has %s); results not recorded", e.ID, e.Ran, e.Now)
}

// VerifyReport is the structured result of a verify run, shared by the CLI's
// --json output and the ticket_verify MCP tool. Dir is the directory the
// commands actually ran in, Implementation the project it is a checkout of
// when the ticket names one through ImplementationField, absent otherwise,
// AcceptanceID the CriteriaIdentity of the criteria that ran, and Candidate the
// caller's name for what was under test, absent when it gave none — the same
// provenance the Test Results record carries. Context is what the commands
// executed under, absent when none ran; the record does not carry it.
type VerifyReport struct {
	ID             string             `json:"id"`
	Dir            string             `json:"dir"`
	Implementation string             `json:"implementation,omitempty"`
	AcceptanceID   string             `json:"acceptance_id"`
	Candidate      string             `json:"candidate,omitempty"`
	Context        *VerifyContext     `json:"context,omitempty"`
	Summary        VerifyCounts       `json:"summary"`
	OK             bool               `json:"ok"`
	Results        []VerifyResultJSON `json:"results"`
	// RecordError reports a failure to write the results back to the ticket.
	// The results themselves are still valid.
	RecordError string `json:"record_error,omitempty"`
}

// VerifyCounts tallies results by status.
type VerifyCounts struct {
	Pass       int `json:"pass"`
	Fail       int `json:"fail"`
	Refused    int `json:"refused"`
	Unverified int `json:"unverified"`
	Waiting    int `json:"waiting"`
	Runnable   int `json:"runnable,omitempty"`
}

// String is the summary of a run, as the CLI prints it and the record opens.
func (c VerifyCounts) String() string {
	s := fmt.Sprintf("%d pass, %d fail, %d refused, %d unverified", c.Pass, c.Fail, c.Refused, c.Unverified)
	if c.Waiting > 0 {
		s += fmt.Sprintf(", %d waiting", c.Waiting)
	}
	return s
}

// VerifyResultJSON is the wire form of a single criterion's outcome.
// OutputFile names a file holding a failed command's whole output, set by
// KeepOutputs; NewVerifyReport leaves it empty.
type VerifyResultJSON struct {
	Criterion          string   `json:"criterion"`
	Command            string   `json:"command,omitempty"`
	Test               string   `json:"test,omitempty"`
	UnverifiableReason string   `json:"unverifiable_reason,omitempty"`
	Status             string   `json:"status"`
	ExitCode           int      `json:"exit_code"`
	Output             string   `json:"output,omitempty"`
	OutputFile         string   `json:"output_file,omitempty"`
	Argv               []string `json:"argv,omitempty"`
}

// NewVerifyReport builds the structured report for a verify run. Its Results
// are in the order of results, one for each.
func NewVerifyReport(id string, prov VerifyProvenance, results []VerifyResult) VerifyReport {
	counts := countVerify(results)
	report := VerifyReport{
		ID:             id,
		Dir:            prov.Dir,
		Implementation: SanitizeControl(prov.Implementation),
		AcceptanceID:   prov.AcceptanceID,
		Candidate:      cleanCandidate(prov.Candidate),
		Summary:        counts,
		// A refusal leaves the criterion unchecked, so the run is not ok. A
		// waiting criterion was never the run's to check.
		OK:      counts.Fail == 0 && counts.Refused == 0,
		Results: []VerifyResultJSON{},
	}
	for _, r := range results {
		report.Results = append(report.Results, VerifyResultJSON{
			Criterion:          r.Criterion.Text,
			Command:            r.Criterion.Command,
			Test:               r.Criterion.TestText,
			UnverifiableReason: r.Criterion.UnverifiableReason,
			Status:             string(r.Status),
			ExitCode:           r.ExitCode,
			Output:             r.Output,
			Argv:               r.Argv,
		})
	}
	return report
}

// KeepOutputs writes each failed criterion's whole output to a file of its own
// in a new private directory, names the file in the report as output_file, and
// returns the directory, empty when nothing was kept. The report's output is
// capped to its tail, which can drop the failing test's name when another
// target's run follows it. A file that cannot be written leaves its result
// without one and says why in its output; the run's results stand. The caller
// decides how long the directory lives.
func KeepOutputs(report *VerifyReport, results []VerifyResult) string {
	dir := ""
	for i, r := range results {
		if r.Status != VerifyFail || r.FullOutput == "" {
			continue
		}
		var err error
		if dir == "" {
			dir, err = os.MkdirTemp("", "tk-verify-")
		}
		if err == nil {
			path := filepath.Join(dir, fmt.Sprintf("criterion-%d.log", i+1))
			if err = os.WriteFile(path, []byte(r.FullOutput), 0o600); err == nil {
				report.Results[i].OutputFile = path
				continue
			}
		}
		report.Results[i].Output += fmt.Sprintf("\nfull output not kept: %v", err)
	}
	return dir
}

func countVerify(results []VerifyResult) VerifyCounts {
	var counts VerifyCounts
	for _, r := range results {
		switch r.Status {
		case VerifyPass:
			counts.Pass++
		case VerifyFail:
			counts.Fail++
		case VerifyRefused:
			counts.Refused++
		case VerifyRunnable:
			counts.Runnable++
		case VerifyWaiting:
			counts.Waiting++
		default:
			counts.Unverified++
		}
	}
	return counts
}

// VerifyAllowReport is the allow-list tk would enforce right now. Allow is nil —
// and omitted — when the config could not be read, with AllowError saying why:
// an unreadable config refuses every command, so reporting the defaults (or an
// empty list, which means a user refused everything) would both be wrong.
type VerifyAllowReport struct {
	Allow      *[]string `json:"allow,omitempty"`
	AllowError string    `json:"allow_error,omitempty"`
}

// VerifyTimeoutReport is the bound a project's verify commands run under: the
// project's verify_timeout, or DefaultVerifyTimeout when it sets none, as a Go
// duration. A set-but-unusable value, or an unreadable config, is TimeoutError
// with no Timeout.
type VerifyTimeoutReport struct {
	Timeout      string `json:"timeout,omitempty"`
	TimeoutError string `json:"timeout_error,omitempty"`
}

// VerifyPolicyReport is both halves for one project, as `tk verify --policy`
// prints them.
type VerifyPolicyReport struct {
	VerifyAllowReport
	VerifyTimeoutReport
}

// NewVerifyAllowReport resolves the allow-list through project.VerifyAllow, the
// call `tk verify` and ticket_verify enforce with.
func NewVerifyAllowReport() VerifyAllowReport {
	allow, err := project.VerifyAllow()
	if err != nil {
		return VerifyAllowReport{AllowError: err.Error()}
	}
	return VerifyAllowReport{Allow: &allow}
}

// NewVerifyTimeoutReport resolves a project's bound through
// project.VerifyTimeout and RunVerify's default for an unset one. cfgErr is the
// error loading cfg: the bound cannot be known then, and the report says so.
func NewVerifyTimeoutReport(cfg project.Config, cfgErr error, name string) VerifyTimeoutReport {
	if cfgErr != nil {
		return VerifyTimeoutReport{TimeoutError: fmt.Sprintf("load ticket config: %v", cfgErr)}
	}
	d, err := project.VerifyTimeout(cfg, name)
	if err != nil {
		return VerifyTimeoutReport{TimeoutError: err.Error()}
	}
	if d == 0 {
		d = DefaultVerifyTimeout
	}
	return VerifyTimeoutReport{Timeout: d.String()}
}
