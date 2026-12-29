package mcp_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// setVerifyCheckouts writes verify_checkouts onto a project's entry, the way the
// host user editing ~/.ticket/config.yaml would.
func setVerifyCheckouts(t *testing.T, name string, checkouts ...string) {
	t.Helper()
	cfg, err := project.Load()
	if err != nil {
		t.Fatal(err)
	}
	p := cfg.Projects[name]
	p.VerifyCheckouts = checkouts
	cfg.UpsertProject(name, p)
	if err := project.Save(cfg); err != nil {
		t.Fatal(err)
	}
}

// markDir sets the marker a criterion reads to report where it ran.
func markDir(t *testing.T, dir, marker string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "marker"), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
}

// cloneOf clones the git repository at repo and adds a linked worktree of the
// clone, giving the clone the same origin repo has.
func cloneOf(t *testing.T, repo string) (clone, worktree string) {
	t.Helper()
	const origin = "https://example.com/alpha.git"
	base := canonical(t, t.TempDir())
	clone, worktree = filepath.Join(base, "clone"), filepath.Join(base, "clone-wt")
	for _, argv := range [][]string{
		{"clone", "-q", repo, clone},
		{"-C", repo, "config", "remote.origin.url", origin},
		{"-C", clone, "config", "remote.origin.url", origin},
		{"-C", clone, "worktree", "add", "-q", worktree},
	} {
		if out, err := exec.Command("git", argv...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", argv, err, out)
		}
	}
	markDir(t, clone, "clone")
	markDir(t, worktree, "clone-wt")
	return clone, worktree
}

func markerTicket(t *testing.T, session *mcp.ClientSession, set map[string]any) string {
	t.Helper()
	args := map[string]any{"title": "Where it ran", "type": "feature", "acceptance": markerAcceptance}
	if set != nil {
		args["set"] = set
	}
	return createTicketID(t, session, args)
}

// assertRefusedNaming runs ticket_verify in dir and holds the refusal to naming
// every accepted checkout, running nothing and recording nothing.
func assertRefusedNaming(t *testing.T, session *mcp.ClientSession, id, dir string, accepted ...string) string {
	t.Helper()
	text := errorText(t, callTool(t, session, "ticket_verify", map[string]any{"id": id, "dir": dir}), "ticket_verify dir "+dir)
	for _, want := range append([]string{"another repository"}, accepted...) {
		if !strings.Contains(text, want) {
			t.Errorf("refusal = %s, want it to name %q", text, want)
		}
	}
	assertNotRanIn(t, dir)
	if shown := showTicket(t, session, id); shown["test_results"] != nil {
		t.Errorf("a refused verify recorded results: %v", shown["test_results"])
	}
	return text
}

func TestVerifyAcceptsConfiguredFurtherCheckout(t *testing.T) {
	session, repoDir := verifyServer(t)
	verifyWorktree(t, repoDir)
	clone, cloneWT := cloneOf(t, repoDir)
	setVerifyCheckouts(t, "alpha", clone)
	id := markerTicket(t, session, nil)

	for dir, marker := range map[string]string{clone: "clone", cloneWT: "clone-wt"} {
		report := verifyReportArgs(t, session, map[string]any{"id": id, "dir": dir})
		if !report.OK || report.Dir != dir || report.Results[0].Output != marker {
			t.Errorf("report = %+v, want a pass reading %q in %q", report, marker, dir)
		}
		if record, _ := showTicket(t, session, id)["test_results"].(string); !strings.Contains(record, "checkout "+dir+"; ") {
			t.Errorf("test_results does not name %q:\n%s", dir, record)
		}
	}
	assertNotRanIn(t, repoDir)

	// With no dir the run stays in the project's path.
	report := verifyReportArgs(t, session, map[string]any{"id": id})
	if !report.OK || report.Dir != repoDir || report.Results[0].Output != "main" {
		t.Errorf("report = %+v, want a pass in the project's path %q", report, repoDir)
	}
}

func TestVerifyRefusesAnUnnamedCloneOfTheSameOrigin(t *testing.T) {
	session, repoDir := verifyServer(t)
	verifyWorktree(t, repoDir)
	named, _ := cloneOf(t, repoDir)
	unnamed, unnamedWT := cloneOf(t, repoDir)
	id := markerTicket(t, session, nil)

	// Without the setting, the refusal is the one there has always been.
	if text := assertRefusedNaming(t, session, id, unnamed, repoDir); strings.Contains(text, "verify_checkouts") {
		t.Errorf("refusal names a setting this project does not have: %s", text)
	}

	setVerifyCheckouts(t, "alpha", named)
	for _, dir := range []string{unnamed, unnamedWT} {
		assertRefusedNaming(t, session, id, dir, repoDir, named)
	}
}

func TestVerifyRefusesAnotherProjectsFurtherCheckout(t *testing.T) {
	session, dirs := implementationServer(t)
	alphaClone, _ := cloneOf(t, dirs.alpha)
	betaClone, betaCloneWT := cloneOf(t, dirs.beta)
	setVerifyCheckouts(t, "alpha", alphaClone)
	setVerifyCheckouts(t, "beta", betaClone)

	own := markerTicket(t, session, nil)
	for _, dir := range []string{betaClone, betaCloneWT} {
		assertRefusedNaming(t, session, own, dir, dirs.alpha, alphaClone)
	}

	// An implementation ticket takes the list of the project it runs in, never
	// the one of the project that tracks it.
	inBeta := markerTicket(t, session, map[string]any{ticket.ImplementationField: "beta"})
	assertRefusedNaming(t, session, inBeta, alphaClone, dirs.beta, betaClone)
	if report := verifyReportArgs(t, session, map[string]any{"id": inBeta, "dir": betaClone}); !report.OK || report.Dir != betaClone {
		t.Errorf("report = %+v, want a pass in beta's further checkout %q", report, betaClone)
	}
}

func TestVerifyIgnoresFurtherCheckoutsInTheSharedConfig(t *testing.T) {
	session, repoDir := verifyServer(t)
	verifyWorktree(t, repoDir)
	clone, cloneWT := cloneOf(t, repoDir)
	path, err := project.SharedConfigPath()
	if err != nil {
		t.Fatal(err)
	}
	shared := "projects:\n    alpha:\n        store: central\n        verify_checkouts:\n            - " + clone + "\n"
	if err := os.WriteFile(path, []byte(shared), 0o644); err != nil {
		t.Fatal(err)
	}
	id := markerTicket(t, session, nil)
	for _, dir := range []string{clone, cloneWT} {
		if text := assertRefusedNaming(t, session, id, dir, repoDir); strings.Contains(text, "verify_checkouts") {
			t.Errorf("refusal offers a checkout the shared config named: %s", text)
		}
	}
}
