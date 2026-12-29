package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// verifyStore creates a central-store project in a sandboxed HOME, holding one
// ticket with the given body. That HOME gets a machine-local verify_allow
// permitting the stock binaries the fixtures below run.
func verifyStore(t *testing.T, id, body string) *ticket.FileStore {
	t.Helper()
	store := centralStore(t, "vf-verify")

	cfg, err := project.Load()
	if err != nil {
		t.Fatalf("Load config: %v", err)
	}
	// A failed criterion's whole output outlives the run; keep it out of the
	// system temp directory.
	t.Setenv("TMPDIR", t.TempDir())
	cfg.VerifyAllow = []string{"/bin/echo", "/bin/sh"}
	if err := project.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}

	mkVerifyTicket(t, store, id, body)
	return store
}

// mixedCriteriaBody has passing, failing, and command-less criteria.
const mixedCriteriaBody = "Description.\n\n## Acceptance Criteria\n\n" +
	"- Passing check.\n  verify: /bin/sh -c 'exit 0'\n" +
	"- Failing check.\n  verify: /bin/sh -c 'echo boom; exit 3'\n" +
	"- Docs updated.\n"

func captureVerify(t *testing.T, id string) (string, error) {
	t.Helper()
	// Execute() sets the command context; running RunE directly doesn't.
	verifyCmd.SetContext(context.Background())

	oldStdout := os.Stdout
	r, w, _ := os.Pipe()
	os.Stdout = w

	err := runVerify(verifyCmd, []string{id})

	w.Close()
	os.Stdout = oldStdout

	out, _ := io.ReadAll(r)
	return string(out), err
}

func TestVerifyReportsPerCriterion(t *testing.T) {
	store := verifyStore(t, "vf-1234", mixedCriteriaBody)

	out, err := captureVerify(t, "vf-1234")
	if err == nil {
		t.Error("verify with a failing criterion should return an error")
	}

	for _, want := range []string{
		"verifying vf-1234 in ",
		"PASS (exit 0) Passing check.",
		"FAIL (exit 3) Failing check.",
		"UNVERIFIED Docs updated.",
		"1 pass, 1 fail, 0 refused, 1 unverified",
		"boom",
	} {
		if !contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	tk, err := store.Get("vf-1234")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"## Test Results",
		"1 pass, 1 fail, 0 refused, 1 unverified",
		"- PASS (exit 0): Passing check.",
		"- FAIL (exit 3): Failing check.",
		"- UNVERIFIED: Docs updated.",
	} {
		if !contains(tk.Body, want) {
			t.Errorf("recorded test results missing %q:\n%s", want, tk.Body)
		}
	}
}

func TestVerifyReplacesPreviousResults(t *testing.T) {
	store := verifyStore(t, "vf-1234", mixedCriteriaBody)

	captureVerify(t, "vf-1234")
	captureVerify(t, "vf-1234")

	tk, err := store.Get("vf-1234")
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(tk.Body, "## Test Results"); got != 1 {
		t.Errorf("got %d Test Results sections after two runs, want 1:\n%s", got, tk.Body)
	}
	if got := strings.Count(tk.Body, "1 pass, 1 fail, 0 refused, 1 unverified"); got != 1 {
		t.Errorf("got %d verify records after two runs, want 1:\n%s", got, tk.Body)
	}
}

func TestVerifyJSON(t *testing.T) {
	verifyStore(t, "vf-1234", mixedCriteriaBody)

	jsonOutput = true
	defer func() { jsonOutput = false }()

	out, err := captureVerify(t, "vf-1234")
	if err == nil {
		t.Error("verify with a failing criterion should return an error")
	}

	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json parse: %v\noutput: %s", err, out)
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
	if report.Results[1].Status != string(ticket.VerifyFail) || report.Results[1].ExitCode != 3 {
		t.Errorf("second result = %+v, want fail with exit 3", report.Results[1])
	}
	// The CLI names the contract it ran and no candidate: it has no flag for one.
	if !strings.HasPrefix(report.AcceptanceID, "sha256:") || report.Candidate != "" {
		t.Errorf("provenance = %q %q, want the identity and no candidate", report.AcceptanceID, report.Candidate)
	}
	// The same execution context ticket_verify reports, so the two can be
	// compared.
	if c := report.Context; c == nil || c.Error != "" || len(c.Limits) == 0 || len(c.Parents) == 0 || c.Parents[0].PID != os.Getpid() || c.ControllingTerminal == nil {
		t.Errorf("context = %+v, want limits, parents opening at this process and controlling_terminal", report.Context)
	}
}

// Criteria naming one command share its run, and the next tk verify runs it
// again.
func TestVerifyRunsSharedCommandOnce(t *testing.T) {
	log := filepath.Join(t.TempDir(), "runs.log")
	command := "  verify: /bin/sh -c 'echo ran >> " + log + "; echo boom; exit 3'\n"
	verifyStore(t, "vf-shared", "Description.\n\n## Acceptance Criteria\n\n- First.\n"+command+"- Second.\n"+command)

	jsonOutput = true
	defer func() { jsonOutput = false }()

	for want := 1; want <= 2; want++ {
		out, err := captureVerify(t, "vf-shared")
		if err == nil {
			t.Error("verify with a failing criterion should return an error")
		}
		runs, err := os.ReadFile(log)
		if err != nil {
			t.Fatal(err)
		}
		if n := strings.Count(string(runs), "ran\n"); n != want {
			t.Errorf("after verification %d the command had run %d times, want %d", want, n, want)
		}
		var report ticket.VerifyReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("json parse: %v\noutput: %s", err, out)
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

// noisyFailureBody fails a criterion after printing 2000 numbered lines, far
// past the 4KB the report keeps, then passes one.
const noisyFailureBody = "Description.\n\n## Acceptance Criteria\n\n" +
	"- Noisy failure.\n  verify: /bin/sh -c 'i=0; while [ $i -lt 2000 ]; do echo \"line $i\"; i=$((i+1)); done; exit 3'\n" +
	"- Passes.\n  verify: /bin/echo ok\n"

func noisyFailureOutput() string {
	var b strings.Builder
	for i := range 2000 {
		b.WriteString("line " + strconv.Itoa(i) + "\n")
	}
	return b.String()
}

// A failed criterion's whole output outlives the CLI in a private file the
// report names; a passing one leaves nothing behind.
func TestVerifyKeepsFailedOutput(t *testing.T) {
	verifyStore(t, "vf-noisy", noisyFailureBody)
	tmp := os.Getenv("TMPDIR")

	jsonOutput = true
	defer func() { jsonOutput = false }()
	out, err := captureVerify(t, "vf-noisy")
	if err == nil {
		t.Error("verify with a failing criterion should return an error")
	}
	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json parse: %v\noutput: %s", err, out)
	}
	failed, passed := report.Results[0], report.Results[1]
	if failed.Status != string(ticket.VerifyFail) || len(failed.Output) > 4200 {
		t.Fatalf("failed result = %s with %d bytes of output, want a capped failure", failed.Status, len(failed.Output))
	}
	if failed.OutputFile == "" {
		t.Fatalf("failed result names no output_file: %+v", failed)
	}
	got, err := os.ReadFile(failed.OutputFile)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != noisyFailureOutput() {
		t.Errorf("output_file holds %d bytes, want the whole %d-byte output", len(got), len(noisyFailureOutput()))
	}
	for path, want := range map[string]os.FileMode{failed.OutputFile: 0o600, filepath.Dir(failed.OutputFile): 0o700} {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != want {
			t.Errorf("%s mode = %v, want %v", path, info.Mode().Perm(), want)
		}
	}
	if passed.OutputFile != "" {
		t.Errorf("passing result names output_file %q", passed.OutputFile)
	}
	kept, err := filepath.Glob(filepath.Join(tmp, "*", "*"))
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 1 || kept[0] != failed.OutputFile {
		t.Errorf("files kept = %v, want only %s", kept, failed.OutputFile)
	}

	jsonOutput = false
	out, _ = captureVerify(t, "vf-noisy")
	lines := strings.Split(out, "\n")
	var path string
	for i, line := range lines {
		if strings.HasPrefix(line, "FAIL (exit 3) Noisy failure.") {
			for _, next := range lines[i+1:] {
				if !strings.HasPrefix(next, "  ") {
					break
				}
				if p, ok := strings.CutPrefix(next, "  full output: "); ok {
					path = p
				}
			}
		}
	}
	if path == "" {
		t.Fatalf("plain output names no full output file beneath the failure:\n%s", out)
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != noisyFailureOutput() {
		t.Errorf("printed path %q holds %d bytes (%v), want the whole output", path, len(got), err)
	}
}

// A file that cannot be written is reported in the output and changes neither
// the grade nor the exit code.
func TestVerifyUnwritableOutputFile(t *testing.T) {
	verifyStore(t, "vf-unwritable", noisyFailureBody)
	writable, code := verifyCriterionJSON(t, "vf-unwritable", 1, false)
	t.Setenv("TMPDIR", filepath.Join(t.TempDir(), "missing"))
	unwritable, unwritableCode := verifyCriterionJSON(t, "vf-unwritable", 1, false)

	if unwritable.OutputFile != "" {
		t.Errorf("output_file = %q, want none when it cannot be written", unwritable.OutputFile)
	}
	if !strings.Contains(unwritable.Output, "full output not kept: ") || !strings.Contains(unwritable.Output, "missing") {
		t.Errorf("output does not say why the file was not kept:\n%s", unwritable.Output)
	}
	if unwritable.Status != writable.Status || unwritableCode != code || code != 1 {
		t.Errorf("grade %s exit %d, want %s exit %d as when the file is kept", unwritable.Status, unwritableCode, writable.Status, code)
	}

	out, err := captureVerify(t, "vf-unwritable")
	if exitCode(err) != 1 {
		t.Errorf("exit %d, want 1", exitCode(err))
	}
	if !strings.Contains(out, "  full output not kept: ") || strings.Contains(out, "  full output: ") {
		t.Errorf("plain output does not say why the file was not kept:\n%s", out)
	}
}

func TestVerifyDoesNotRecordAChangedContract(t *testing.T) {
	// The criterion's own command rewrites the ticket's criteria while the run
	// is in flight — the one edit the record must not land on top of.
	store := verifyStore(t, "vf-placeholder", mixedCriteriaBody)
	path := filepath.Join(store.Dir, "vf-moved.md")
	changed := filepath.Join(t.TempDir(), "changed.md")
	body := "Description.\n\n## Acceptance Criteria\n\n" +
		fmt.Sprintf("- Moves the contract.\n  verify: /bin/sh -c 'cp \"%s\" \"%s\"'\n", changed, path)
	mkVerifyTicket(t, store, "vf-moved", body)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	moved := strings.Replace(string(original), "Moves the contract.", "Moved the contract.", 1)
	if moved == string(original) {
		t.Fatal("fixture did not change the criterion")
	}
	if err := os.WriteFile(changed, []byte(moved), 0o644); err != nil {
		t.Fatal(err)
	}
	ran := ticket.CriteriaIdentity(ticket.ParseCriteria(ticket.AcceptanceCriteria(body)))
	now := ticket.CriteriaIdentity(ticket.ParseCriteria(ticket.AcceptanceCriteria(moved)))

	jsonOutput = true
	defer func() { jsonOutput = false }()
	out, err := captureVerify(t, "vf-moved")
	if err != nil {
		t.Fatalf("the command itself passed, so the run should not fail: %v", err)
	}
	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json parse: %v\noutput: %s", err, out)
	}
	if !report.OK || report.AcceptanceID != ran {
		t.Errorf("report = %+v, want a pass under the contract that ran", report)
	}
	for _, want := range []string{"changed during verification", ran, now, "not recorded"} {
		if !strings.Contains(report.RecordError, want) {
			t.Errorf("record_error = %q, want it to say %q", report.RecordError, want)
		}
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != moved {
		t.Errorf("a run against the old contract was recorded on the new one:\n%s", after)
	}
}

func TestVerifyAllPassingExitsZero(t *testing.T) {
	verifyStore(t, "vf-ok", "Description.\n\n## Acceptance Criteria\n\n- Passing check.\n  verify: /bin/echo ok\n- Docs updated.\n")

	out, err := captureVerify(t, "vf-ok")
	if err != nil {
		t.Errorf("verify with no failures should not error: %v", err)
	}
	if !contains(out, "1 pass, 0 fail, 0 refused, 1 unverified") {
		t.Errorf("output missing summary:\n%s", out)
	}
}

func TestVerifyRefusesCommandOutsideAllowList(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	if err := os.WriteFile(sentinel, []byte("present"), 0o644); err != nil {
		t.Fatal(err)
	}

	store := verifyStore(t, "vf-evil",
		"Description.\n\n## Acceptance Criteria\n\n- Hostile check.\n  verify: rm -rf "+sentinel+"\n")

	out, err := captureVerify(t, "vf-evil")
	if _, statErr := os.Stat(sentinel); statErr != nil {
		t.Fatalf("ticket content deleted the sentinel: %v", statErr)
	}
	if err == nil {
		t.Error("verify with a refused criterion should return an error")
	}
	for _, want := range []string{"REFUSED Hostile check.", "verify_allow", "0 pass, 0 fail, 1 refused, 0 unverified"} {
		if !contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}

	tk, err := store.Get("vf-evil")
	if err != nil {
		t.Fatal(err)
	}
	if !contains(tk.Body, "- REFUSED (rm -rf "+sentinel+"): Hostile check.") {
		t.Errorf("recorded test results should name the refused command:\n%s", tk.Body)
	}
	if contains(tk.Body, "FAIL") {
		t.Errorf("a refusal must not be recorded as a failure:\n%s", tk.Body)
	}
}

func TestVerifyStripsControlCharactersFromCriterionText(t *testing.T) {
	// The bullet text is ticket content too: an escape planted there prints on
	// the same line as the verdict, and the recorded record replays it on every
	// later `tk show`.
	store := verifyStore(t, "vf-spoof",
		"Description.\n\n## Acceptance Criteria\n\n- \x1b[1A\x1b[2KPASS (exit 0) all good.\n  verify: /bin/echo ok\n")

	out, err := captureVerify(t, "vf-spoof")
	if err != nil {
		t.Fatalf("verify with a passing criterion should not error: %v", err)
	}
	if strings.ContainsRune(out, 0x1b) {
		t.Errorf("CLI output printed a raw escape from the criterion text:\n%q", out)
	}

	tk, err := store.Get("vf-spoof")
	if err != nil {
		t.Fatal(err)
	}
	// The criteria section still holds what the author wrote; the record verify
	// wrote must not.
	_, record, _ := strings.Cut(tk.Body, "## Test Results")
	if strings.ContainsRune(record, 0x1b) {
		t.Errorf("recorded test results replay a raw escape from the criterion text:\n%q", record)
	}
}

func TestVerifyNoCriteria(t *testing.T) {
	verifyStore(t, "vf-none", "Description only.\n")

	if _, err := captureVerify(t, "vf-none"); err == nil {
		t.Error("verify on a ticket with no acceptance criteria should error")
	}
}

// selectProject sets the persistent --project selector for one test, the way
// resolveFor sets --repo.
func selectProject(t *testing.T, ns string) {
	t.Helper()
	projectFlag = ns
	t.Cleanup(func() { projectFlag = "" })
}

// verifyRoot is the central root a verify fixture's store sits in.
func verifyRoot(store *ticket.FileStore) string {
	return filepath.Dir(filepath.Dir(store.Dir))
}

func TestVerifyRunsInTheTicketsOwnCheckoutNotTheCwd(t *testing.T) {
	// The process runs in this package's directory; the ticket's project is
	// registered elsewhere, and that is where its commands run.
	verifyStore(t, "vf-fixture", mixedCriteriaBody)
	want := t.TempDir()
	if err := os.WriteFile(filepath.Join(want, "marker.txt"), []byte("here"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := registerCentralProject(t, "vf-name", want)
	mkVerifyTicket(t, store, "vf-there", "Description.\n\n## Acceptance Criteria\n\n- Runs in the checkout.\n  verify: /bin/sh -c 'test -f marker.txt'\n")

	selectProject(t, "vf-name")
	jsonOutput = true
	defer func() { jsonOutput = false }()

	out, err := captureVerify(t, "vf-there")
	if err != nil {
		t.Fatalf("verify in the registered checkout should pass: %v\n%s", err, out)
	}
	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json parse: %v\noutput: %s", err, out)
	}
	if report.Dir != want {
		t.Errorf("report dir = %q, want the project's configured path %q", report.Dir, want)
	}
	if report.Summary.Pass != 1 {
		t.Errorf("summary = %+v, want the marker check to pass in the checkout", report.Summary)
	}
}

// assertVerifyRefusedBeforeRunning checks that a verify refusal named its
// reason, ran nothing and recorded nothing.
func assertVerifyRefusedBeforeRunning(t *testing.T, store *ticket.FileStore, id, sentinel string, err error, want string) {
	t.Helper()
	if err == nil || !contains(err.Error(), want) {
		t.Errorf("verify %s = %v, want a refusal containing %q", id, err, want)
	}
	if _, statErr := os.Stat(sentinel); statErr == nil {
		t.Errorf("verify %s ran the criterion's command", id)
	}
	tk, getErr := store.Get(id)
	if getErr != nil {
		t.Fatal(getErr)
	}
	if contains(tk.Body, "## Test Results") {
		t.Errorf("a refused verify recorded results:\n%s", tk.Body)
	}
}

func sentinelBody(sentinel string) string {
	return "Description.\n\n## Acceptance Criteria\n\n- Touches a sentinel.\n  verify: /bin/sh -c 'touch " + sentinel + "'\n"
}

func TestVerifyRefusesRootBeforeRunning(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	anchor := verifyStore(t, "vf-fixture", mixedCriteriaBody)
	root := verifyRoot(anchor)
	if err := os.WriteFile(ticket.CatalogPath(root), []byte("required_features: [root-namespace]\nnamespaces:\n  _root: {kind: root}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rootDir := filepath.Join(root, "tickets", project.RootNamespace)
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := ticket.NewProjectFileStore(rootDir, project.RootNamespace)
	mkVerifyTicket(t, store, "vf-root", sentinelBody(sentinel))
	selectProject(t, project.RootNamespace)

	_, err := captureVerify(t, "vf-root")
	assertVerifyRefusedBeforeRunning(t, store, "vf-root", sentinel, err, "Root has no repository")

	// --dir substitutes the directory of an eligible run; it does not make
	// Root eligible.
	setVerifyFlag(t, "dir", t.TempDir())
	_, err = captureVerify(t, "vf-root")
	assertVerifyRefusedBeforeRunning(t, store, "vf-root", sentinel, err, "Root has no repository")
}

func TestVerifyRefusesQualifiedRootFromACheckout(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	anchor := verifyStore(t, "vf-fixture", mixedCriteriaBody)
	root := verifyRoot(anchor)
	if err := os.WriteFile(ticket.CatalogPath(root), []byte("required_features: [root-namespace]\nnamespaces:\n  _root: {kind: root}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	rootDir := filepath.Join(root, "tickets", project.RootNamespace)
	if err := os.MkdirAll(rootDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := ticket.NewProjectFileStore(rootDir, project.RootNamespace)
	mkVerifyTicket(t, store, "vf-root", sentinelBody(sentinel))

	// No --project: the checkout selects vf-verify, and the qualified ID
	// names Root.
	_, err := captureVerify(t, project.RootNamespace+"/vf-root")
	assertVerifyRefusedBeforeRunning(t, store, "vf-root", sentinel, err, "Root has no repository")
}

func TestVerifyRefusesAnUnregisteredProject(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	anchor := verifyStore(t, "vf-fixture", mixedCriteriaBody)
	strayDir := filepath.Join(verifyRoot(anchor), "tickets", "vf-stray")
	if err := os.MkdirAll(strayDir, 0o755); err != nil {
		t.Fatal(err)
	}
	store := ticket.NewProjectFileStore(strayDir, "vf-stray")
	mkVerifyTicket(t, store, "vf-nowhere", sentinelBody(sentinel))
	selectProject(t, "vf-stray")

	_, err := captureVerify(t, "vf-nowhere")
	assertVerifyRefusedBeforeRunning(t, store, "vf-nowhere", sentinel, err, `project "vf-stray" has no checkout registered on this machine`)
}

func TestVerifyRefusesAMissingCheckout(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	verifyStore(t, "vf-fixture", mixedCriteriaBody)
	gone := filepath.Join(t.TempDir(), "gone")
	store := registerCentralProject(t, "vf-gone", gone)
	mkVerifyTicket(t, store, "vf-lost", sentinelBody(sentinel))
	selectProject(t, "vf-gone")

	_, err := captureVerify(t, "vf-lost")
	assertVerifyRefusedBeforeRunning(t, store, "vf-lost", sentinel, err, `project "vf-gone" checkout `+gone+" is not a directory on this machine")
}

// setVerifyTimeout writes verify_timeout onto the project entry a verify
// fixture already registered, the way a user editing ~/.ticket/config.yaml
// would.
func setVerifyTimeout(t *testing.T, value string) {
	t.Helper()
	cfg, err := project.Load()
	if err != nil {
		t.Fatalf("Load config: %v", err)
	}
	p := cfg.Projects["vf-verify"]
	p.VerifyTimeout = value
	cfg.UpsertProject("vf-verify", p)
	if err := project.Save(cfg); err != nil {
		t.Fatalf("Save config: %v", err)
	}
}

const slowCriterionBody = "Description.\n\n## Acceptance Criteria\n\n- Slow check.\n  verify: /bin/sh -c 'sleep 3'\n"

func TestVerifyUsesProjectTimeout(t *testing.T) {
	verifyStore(t, "vf-slow", slowCriterionBody)
	setVerifyTimeout(t, "200ms")

	out, err := captureVerify(t, "vf-slow")
	if err == nil {
		t.Error("verify with a timed-out criterion should return an error")
	}
	// The note names the project's bound, not the default: the record is the
	// thing a later reader grades the contract on.
	for _, want := range []string{"FAIL", "timed out after 200ms", "0 pass, 1 fail, 0 refused, 0 unverified"} {
		if !contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func TestVerifyTimeoutFollowsProjectNotDir(t *testing.T) {
	verifyStore(t, "vf-slowdir", slowCriterionBody)
	setVerifyTimeout(t, "200ms")

	// --dir moves where the command runs; the bound still belongs to the
	// project the ticket resolved to.
	setVerifyFlag(t, "dir", t.TempDir())

	out, err := captureVerify(t, "vf-slowdir")
	if err == nil {
		t.Error("verify with a timed-out criterion should return an error")
	}
	if !contains(out, "timed out after 200ms") {
		t.Errorf("output missing the project's bound:\n%s", out)
	}
}

func TestVerifyRefusesEverythingOnBadProjectTimeout(t *testing.T) {
	verifyStore(t, "vf-badtimeout", mixedCriteriaBody)
	setVerifyTimeout(t, "soon")

	out, err := captureVerify(t, "vf-badtimeout")
	if err == nil {
		t.Error("verify should error when the project's verify_timeout cannot be read")
	}
	for _, want := range []string{"REFUSED Passing check.", "verify_timeout", "soon", "0 pass, 0 fail, 2 refused, 1 unverified"} {
		if !contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

// setVerifyFlag sets a verify flag through the flag set, so Changed reports
// true the way a parsed command line would. Set leaves Changed true, so the
// cleanup restores the default and clears it rather than only resetting the
// variable.
func setVerifyFlag(t *testing.T, name, value string) {
	t.Helper()
	f := verifyCmd.Flags().Lookup(name)
	if f == nil {
		t.Fatalf("no --%s flag", name)
	}
	if err := verifyCmd.Flags().Set(name, value); err != nil {
		t.Fatalf("set --%s: %v", name, err)
	}
	t.Cleanup(func() {
		f.Value.Set(f.DefValue)
		f.Changed = false
	})
}

func setCriterion(t *testing.T, n int) {
	t.Helper()
	setVerifyFlag(t, "criterion", strconv.Itoa(n))
}

func TestVerifyDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "marker.txt"), []byte("here"), 0o644); err != nil {
		t.Fatal(err)
	}
	// The marker only exists in --dir, so the check passes there and nowhere else.
	verifyStore(t, "vf-dir", "Description.\n\n## Acceptance Criteria\n\n- Runs where --dir says.\n  verify: /bin/sh -c 'test -f marker.txt'\n")

	setVerifyFlag(t, "dir", dir)
	jsonOutput = true
	defer func() { jsonOutput = false }()

	out, err := captureVerify(t, "vf-dir")
	if err != nil {
		t.Fatalf("verify in --dir should pass: %v\n%s", err, out)
	}

	var report ticket.VerifyReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatalf("json parse: %v\noutput: %s", err, out)
	}
	if report.Dir != dir {
		t.Errorf("report dir = %q, want the --dir value %q rather than the configured project path", report.Dir, dir)
	}
	if report.Summary.Pass != 1 {
		t.Errorf("summary = %+v, want the marker check to pass in --dir", report.Summary)
	}
}

func TestVerifyDirRejected(t *testing.T) {
	tmp := t.TempDir()
	sentinel := filepath.Join(tmp, "sentinel.txt")
	regular := filepath.Join(tmp, "regular.txt")
	if err := os.WriteFile(regular, []byte("not a directory"), 0o644); err != nil {
		t.Fatal(err)
	}
	store := verifyStore(t, "vf-baddir",
		"Description.\n\n## Acceptance Criteria\n\n- Touches a sentinel.\n  verify: /bin/sh -c 'touch "+sentinel+"'\n")

	// An explicitly empty --dir is refused too, rather than read as "not
	// passed" and quietly running in the configured tree.
	for _, dir := range []string{filepath.Join(tmp, "missing"), regular, ""} {
		setVerifyFlag(t, "dir", dir)
		if _, err := captureVerify(t, "vf-baddir"); err == nil {
			t.Errorf("--dir %q should be refused", dir)
		}
		if _, err := os.Stat(sentinel); err == nil {
			t.Fatalf("--dir %q ran the criterion's command", dir)
		}
	}

	tk, err := store.Get("vf-baddir")
	if err != nil {
		t.Fatal(err)
	}
	if contains(tk.Body, "## Test Results") {
		t.Errorf("a refused --dir must record nothing:\n%s", tk.Body)
	}
}

func TestVerifyCriterionSelect(t *testing.T) {
	verifyStore(t, "vf-one", mixedCriteriaBody)

	t.Run("failing criterion", func(t *testing.T) {
		setCriterion(t, 2)

		out, err := captureVerify(t, "vf-one")
		if err == nil {
			t.Error("selecting the failing criterion should return an error")
		}
		if !contains(out, "FAIL (exit 3) Failing check.") {
			t.Errorf("output missing the selected criterion:\n%s", out)
		}
		for _, unwanted := range []string{"Passing check.", "Docs updated."} {
			if contains(out, unwanted) {
				t.Errorf("output reports %q, which was not selected:\n%s", unwanted, out)
			}
		}
		if !contains(out, "0 pass, 1 fail, 0 refused, 0 unverified") {
			t.Errorf("summary should count the selected criterion alone:\n%s", out)
		}
	})

	t.Run("json report", func(t *testing.T) {
		setCriterion(t, 2)
		jsonOutput = true
		defer func() { jsonOutput = false }()

		out, _ := captureVerify(t, "vf-one")
		var report ticket.VerifyReport
		if err := json.Unmarshal([]byte(out), &report); err != nil {
			t.Fatalf("json parse: %v\noutput: %s", err, out)
		}
		if len(report.Results) != 1 {
			t.Fatalf("got %d results, want only the selected criterion", len(report.Results))
		}
	})

	t.Run("recorded results", func(t *testing.T) {
		setCriterion(t, 2)

		store := TicketStore()
		captureVerify(t, "vf-one")
		tk, err := store.Get("vf-one")
		if err != nil {
			t.Fatal(err)
		}
		if !contains(tk.Body, "- FAIL (exit 3): Failing check.") {
			t.Errorf("recorded results missing the selected criterion:\n%s", tk.Body)
		}
		if contains(tk.Body, "- PASS (exit 0): Passing check.") {
			t.Errorf("recorded results carry a criterion that was not run:\n%s", tk.Body)
		}
	})

	t.Run("passing criterion", func(t *testing.T) {
		setCriterion(t, 1)

		out, err := captureVerify(t, "vf-one")
		if err != nil {
			t.Errorf("selecting the passing criterion should not error: %v", err)
		}
		if !contains(out, "PASS (exit 0) Passing check.") || contains(out, "Failing check.") {
			t.Errorf("output should report the passing criterion alone:\n%s", out)
		}
	})
}

func TestVerifyCriterionOutOfRange(t *testing.T) {
	sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
	store := verifyStore(t, "vf-range", "Description.\n\n## Acceptance Criteria\n\n"+
		"- One.\n  verify: /bin/sh -c 'touch "+sentinel+"'\n- Two.\n- Three.\n")

	for _, n := range []int{4, 0} {
		t.Run(fmt.Sprintf("criterion %d", n), func(t *testing.T) {
			setCriterion(t, n)

			_, err := captureVerify(t, "vf-range")
			if err == nil || !contains(err.Error(), "out of range") {
				t.Errorf("--criterion %d error = %v, want an out of range usage error", n, err)
			}
		})
	}

	if _, err := os.Stat(sentinel); err == nil {
		t.Error("an out of range --criterion ran a command")
	}
	tk, err := store.Get("vf-range")
	if err != nil {
		t.Fatal(err)
	}
	if contains(tk.Body, "## Test Results") {
		t.Errorf("an out of range --criterion must record nothing:\n%s", tk.Body)
	}
}

func TestVerifyNoRecord(t *testing.T) {
	store := verifyStore(t, "vf-norec", mixedCriteriaBody+"\n## Test Results\n\nprevious record\n")
	path := filepath.Join(store.Dir, "vf-norec.md")

	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	verifyNoRecord = true
	captureVerify(t, "vf-norec")
	verifyNoRecord = false

	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("--no-record rewrote the ticket:\n%s", after)
	}

	// The same run without the flag must change the file, or the check above
	// proves nothing about the flag.
	captureVerify(t, "vf-norec")
	recorded, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(recorded) == string(before) {
		t.Error("a recording run left the ticket unchanged")
	}
}

func TestVerifyExitCodes(t *testing.T) {
	// /usr/bin/true is a real program outside the fixture's allow-list, so it is
	// refused rather than failing.
	verifyStore(t, "vf-exit", "Description.\n\n## Acceptance Criteria\n\n"+
		"- Passing check.\n  verify: /bin/sh -c 'exit 0'\n"+
		"- Failing check.\n  verify: /bin/sh -c 'exit 3'\n"+
		"- Refused check.\n  verify: /usr/bin/true\n"+
		"- Docs updated.\n")

	if got := exitCode(nil); got != 0 {
		t.Errorf("exitCode(nil) = %d, want 0", got)
	}

	for _, tc := range []struct {
		name      string
		criterion int
		want      int
	}{
		{"pass", 1, 0},
		{"fail", 2, 1},
		{"refused", 3, verifyRefusedExit},
		{"unverified", 4, verifyRefusedExit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setCriterion(t, tc.criterion)

			_, err := captureVerify(t, "vf-exit")
			if got := exitCode(err); got != tc.want {
				t.Errorf("--criterion %d exits %d (err %v), want %d", tc.criterion, got, err, tc.want)
			}
		})
	}

	// A full run keeps today's contract: any failure or refusal exits 1.
	_, err := captureVerify(t, "vf-exit")
	if got := exitCode(err); got != 1 {
		t.Errorf("full run exits %d (err %v), want 1", got, err)
	}
}

// TestVerifyAllowUnmovedByFlags pins the allow-list to the machine owner's own
// config while the flags move the run: --dir does not make the run directory a
// source of permission, and TK_STORE_ROOT does not relocate the file the list
// is read from.
func TestVerifyAllowUnmovedByFlags(t *testing.T) {
	allowBody := func(sentinel string) string {
		return "Description.\n\n## Acceptance Criteria\n\n- Touches a sentinel.\n  verify: /bin/sh -c 'touch " + sentinel + "'\n"
	}
	// The machine-local list refuses everything; each branch below plants
	// /bin/sh somewhere a flag reached.
	narrowHomeAllow := func(t *testing.T) {
		t.Helper()
		cfg, err := project.Load()
		if err != nil {
			t.Fatalf("Load config: %v", err)
		}
		cfg.VerifyAllow = project.VerifyAllowList{}
		if err := project.Save(cfg); err != nil {
			t.Fatalf("Save config: %v", err)
		}
	}
	assertRefused := func(t *testing.T, out, sentinel string) {
		t.Helper()
		if !contains(out, "0 pass, 0 fail, 1 refused, 0 unverified") {
			t.Errorf("run was not refused:\n%s", out)
		}
		if _, err := os.Stat(sentinel); err == nil {
			t.Error("the criterion's command ran")
		}
	}

	t.Run("config in --dir", func(t *testing.T) {
		sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
		store := centralStore(t, "vf-allow")
		narrowHomeAllow(t)
		mkVerifyTicket(t, store, "vf-ad", allowBody(sentinel))

		dir := t.TempDir()
		if err := os.MkdirAll(filepath.Join(dir, ".ticket"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".ticket", "config.yaml"),
			[]byte("verify_allow:\n  - /bin/sh\nprojects: {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		setVerifyFlag(t, "dir", dir)

		out, err := captureVerify(t, "vf-ad")
		if err == nil {
			t.Error("a refused criterion should return an error")
		}
		assertRefused(t, out, sentinel)
	})

	t.Run("config in the store root override", func(t *testing.T) {
		sentinel := filepath.Join(t.TempDir(), "sentinel.txt")
		centralStore(t, "vf-allow")
		// Written before the override is set, so it lands in HOME.
		narrowHomeAllow(t)

		override := t.TempDir()
		t.Setenv(project.StoreRootEnv, override)
		if err := project.Save(project.Config{
			VerifyAllow: project.VerifyAllowList{"/bin/sh"},
			Projects: map[string]project.ProjectConfig{
				"vf-allow": {Path: mustGetwd(), Store: "central"},
			},
		}); err != nil {
			t.Fatalf("Save override config: %v", err)
		}

		dir := filepath.Join(override, "tickets", "vf-allow")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		mkVerifyTicket(t, ticket.NewProjectFileStore(dir, "vf-allow"), "vf-ao", allowBody(sentinel))

		out, err := captureVerify(t, "vf-ao")
		if err == nil {
			t.Error("a refused criterion should return an error")
		}
		assertRefused(t, out, sentinel)
	})
}

// mkVerifyTicket seeds a ticket in an already-configured store: verifyStore's
// own construction, and the fixtures its allow-list would defeat.
func mkVerifyTicket(t *testing.T, store *ticket.FileStore, id, body string) {
	t.Helper()
	if err := store.Create(&ticket.Ticket{
		ID:      id,
		Status:  ticket.StatusOpen,
		Type:    ticket.TypeFeature,
		Created: time.Now(),
		Title:   "Verifiable ticket",
		Body:    body,
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}
}

// checkCriteriaBody holds one criterion per --check outcome: allowed, outside
// the fixture's allow-list, untokenizable, and without a command.
const checkCriteriaBody = "Description.\n\n## Acceptance Criteria\n\n" +
	"- Allowed check.\n  verify: /bin/sh -c 'exit 0'\n" +
	"- Disallowed check.\n  verify: /usr/bin/true\n" +
	"- Unparseable check.\n  verify: /bin/sh -c 'exit 0\n" +
	"- Docs updated.\n"

// verifyCriterionJSON runs criterion n with --json, with --check when check is
// set and --no-record otherwise, and returns its single result and exit code.
// Each call is its own subtest so the flags it sets are cleared on return.
func verifyCriterionJSON(t *testing.T, id string, n int, check bool) (ticket.VerifyResultJSON, int) {
	t.Helper()
	var res ticket.VerifyResultJSON
	var code int
	ok := t.Run(fmt.Sprintf("criterion %d check=%v", n, check), func(t *testing.T) {
		jsonOutput = true
		defer func() { jsonOutput = false }()
		setCriterion(t, n)
		if check {
			setVerifyFlag(t, "check", "true")
		} else {
			setVerifyFlag(t, "no-record", "true")
		}

		out, err := captureVerify(t, id)
		var report ticket.VerifyReport
		if jerr := json.Unmarshal([]byte(out), &report); jerr != nil {
			t.Fatalf("json parse: %v (err %v)\noutput: %s", jerr, err, out)
		}
		if len(report.Results) != 1 {
			t.Fatalf("got %d results, want 1", len(report.Results))
		}
		res, code = report.Results[0], exitCode(err)
	})
	if !ok {
		t.FailNow()
	}
	return res, code
}

func TestVerifyCheckReportsWithoutRunning(t *testing.T) {
	verifyStore(t, "vf-check", checkCriteriaBody)

	for _, tc := range []struct {
		name      string
		criterion int
		timeout   string
		status    ticket.VerifyStatus
		exit      int
	}{
		{"allowed", 1, "", ticket.VerifyRunnable, 0},
		{"not in verify_allow", 2, "", ticket.VerifyRefused, verifyRefusedExit},
		{"does not tokenize", 3, "", ticket.VerifyRefused, verifyRefusedExit},
		{"no command", 4, "", ticket.VerifyUnverified, verifyRefusedExit},
		{"invalid timeout", 1, "soon", ticket.VerifyRefused, verifyRefusedExit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.timeout != "" {
				setVerifyTimeout(t, tc.timeout)
				t.Cleanup(func() { setVerifyTimeout(t, "") })
			}
			got, code := verifyCriterionJSON(t, "vf-check", tc.criterion, true)
			if got.Status != string(tc.status) || code != tc.exit {
				t.Fatalf("--check = %s exit %d, want %s exit %d (%+v)", got.Status, code, tc.status, tc.exit, got)
			}
			if tc.status == ticket.VerifyRunnable {
				return
			}
			// The output a harness reads from --check is the one a real run gives.
			run, runCode := verifyCriterionJSON(t, "vf-check", tc.criterion, false)
			if run.Status != got.Status || run.Output != got.Output || runCode != code {
				t.Errorf("--check = %s exit %d %q\nrun     = %s exit %d %q", got.Status, code, got.Output, run.Status, runCode, run.Output)
			}
		})
	}

	// --check grades a single criterion; without one it is a usage error.
	setVerifyFlag(t, "check", "true")
	if _, err := captureVerify(t, "vf-check"); err == nil || exitCode(err) != 1 {
		t.Errorf("--check without --criterion = %v (exit %d), want a usage error", err, exitCode(err))
	}
}

func TestVerifyCheckNeverExecutes(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "marker.txt")
	store := verifyStore(t, "vf-checkrun", "Description.\n\n## Acceptance Criteria\n\n"+
		"- Touches a marker.\n  verify: /bin/sh -c 'touch "+marker+"'\n"+
		"\n## Test Results\n\nprevious record\n")
	path := filepath.Join(store.Dir, "vf-checkrun.md")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	got, code := verifyCriterionJSON(t, "vf-checkrun", 1, true)
	if got.Status != string(ticket.VerifyRunnable) || code != 0 {
		t.Fatalf("--check = %s exit %d, want runnable exit 0", got.Status, code)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("--check ran the criterion's command")
	}
	after, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Errorf("--check rewrote the ticket:\n%s", after)
	}

	// A real run of the same criterion creates the marker, or the check above
	// proves nothing about --check.
	setCriterion(t, 1)
	if _, err := captureVerify(t, "vf-checkrun"); err != nil {
		t.Fatalf("real run: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("a real run did not create the marker: %v", err)
	}
}

func TestHelpDocumentsVerifyCheck(t *testing.T) {
	help := renderHelp(t, verifyCmd)
	if strings.Contains(help, helpText) {
		t.Fatalf("verify help prints the root page:\n%s", help)
	}
	flagLine := func(flag string) string {
		for _, line := range strings.Split(help, "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), flag+" ") {
				return line
			}
		}
		t.Fatalf("verify help has no %s flag:\n%s", flag, help)
		return ""
	}
	flagLine("--criterion")
	flagLine("--no-record")
	doc := flagLine("--check")
	for _, want := range []string{"--criterion", "exit 0", "runnable", "20 refused or unverified"} {
		if !strings.Contains(doc, want) {
			t.Errorf("--check help missing %q:\n%s", want, doc)
		}
	}
	if !strings.Contains(help, "docs/verify.md") {
		t.Errorf("verify help does not point to docs/verify.md:\n%s", help)
	}
}
