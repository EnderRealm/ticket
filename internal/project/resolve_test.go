package project

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain replaces the global and system git config, as cmd's TestMain does,
// so neither the fixtures' git nor the git the code under test runs sees a
// developer's `commit.gpgsign` or similar setting, which fails a fixture
// commit. GIT_CONFIG_GLOBAL is a file rather than os.DevNull so it can turn off
// auto-maintenance: each fixture commit otherwise spawns a detached
// `git maintenance run --auto` that can still be writing into the repo while
// t.TempDir removes it.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "tk-test-gitconfig")
	if err != nil {
		panic(err)
	}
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

func TestResolveName(t *testing.T) {
	t.Run("explicit flag wins", func(t *testing.T) {
		cfg := Config{Projects: map[string]ProjectConfig{
			"config-match": {Path: "/some/path", Store: "central"},
		}}
		name, source := ResolveName(cfg, "/some/path", "explicit-name")
		if name != "explicit-name" {
			t.Errorf("name = %q, want explicit-name", name)
		}
		if source != "flag" {
			t.Errorf("source = %q, want flag", source)
		}
	})

	t.Run("config path match", func(t *testing.T) {
		dir := t.TempDir()
		cfg := Config{Projects: map[string]ProjectConfig{
			"matched": {Path: dir, Store: "central"},
		}}
		name, source := ResolveName(cfg, dir, "")
		if name != "matched" {
			t.Errorf("name = %q, want matched", name)
		}
		if source != "config" {
			t.Errorf("source = %q, want config", source)
		}
	})

	t.Run("dirname fallback", func(t *testing.T) {
		dir := t.TempDir()
		cfg := Config{Projects: map[string]ProjectConfig{}}
		name, source := ResolveName(cfg, dir, "")
		expected := filepath.Base(dir)
		if name != expected {
			t.Errorf("name = %q, want %q", name, expected)
		}
		// Source is either git_remote or dirname depending on whether git is available
		if source != "dirname" && source != "git_remote" {
			t.Errorf("source = %q, want dirname or git_remote", source)
		}
	})

	t.Run("empty explicit is ignored", func(t *testing.T) {
		dir := t.TempDir()
		cfg := Config{Projects: map[string]ProjectConfig{}}
		name, _ := ResolveName(cfg, dir, "   ")
		if name == "" {
			t.Error("should resolve via fallback, not return empty")
		}
	})
}

func TestDetectProjectPath(t *testing.T) {
	dir := t.TempDir()
	result := DetectProjectPath(dir)
	if result == "" {
		t.Error("DetectProjectPath returned empty")
	}
}

func TestMatchProjectByPath(t *testing.T) {
	t.Run("exact match", func(t *testing.T) {
		dir := t.TempDir()
		cfg := Config{Projects: map[string]ProjectConfig{
			"proj": {Path: dir},
		}}
		name, ok := matchProjectByPath(cfg, dir)
		if !ok || name != "proj" {
			t.Errorf("matchProjectByPath = (%q, %v), want (proj, true)", name, ok)
		}
	})

	t.Run("subdirectory match", func(t *testing.T) {
		dir := t.TempDir()
		sub := filepath.Join(dir, "subdir")
		os.MkdirAll(sub, 0o755)
		cfg := Config{Projects: map[string]ProjectConfig{
			"proj": {Path: dir},
		}}
		name, ok := matchProjectByPath(cfg, sub)
		if !ok || name != "proj" {
			t.Errorf("subdirectory match = (%q, %v), want (proj, true)", name, ok)
		}
	})

	t.Run("no match", func(t *testing.T) {
		cfg := Config{Projects: map[string]ProjectConfig{
			"proj": {Path: "/nonexistent/path"},
		}}
		_, ok := matchProjectByPath(cfg, "/completely/different")
		if ok {
			t.Error("should not match")
		}
	})

	t.Run("longest path wins", func(t *testing.T) {
		parent := t.TempDir()
		child := filepath.Join(parent, "child")
		os.MkdirAll(child, 0o755)
		cfg := Config{Projects: map[string]ProjectConfig{
			"parent": {Path: parent},
			"child":  {Path: child},
		}}
		name, ok := matchProjectByPath(cfg, child)
		if !ok || name != "child" {
			t.Errorf("longest path match = (%q, %v), want (child, true)", name, ok)
		}
	})
}

func TestResolveNameRejectsPathTraversal(t *testing.T) {
	cfg := Config{Projects: map[string]ProjectConfig{}}
	dir := t.TempDir()

	name, source := ResolveName(cfg, dir, "../../etc")
	if name != "" {
		t.Errorf("path traversal name should be rejected, got %q", name)
	}
	if source != "none" {
		t.Errorf("source = %q, want none", source)
	}

	name, _ = ResolveName(cfg, dir, "foo/bar")
	if name != "" {
		t.Errorf("name with slash should be rejected, got %q", name)
	}
}

func TestValidName(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"ticket", true},
		{".", false},
		{"..", false},
		{"", false},
		{"foo/bar", false},
	}
	for _, tc := range cases {
		if got := ValidName(tc.name); got != tc.want {
			t.Errorf("ValidName(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestProjectFromDir(t *testing.T) {
	dir := t.TempDir()
	name, ok := projectFromDir(dir)
	if !ok {
		t.Fatal("projectFromDir should succeed for temp dir")
	}
	if name == "" || name == "." || name == "/" {
		t.Errorf("unexpected dirname: %q", name)
	}
}

func TestExecutionDir(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	checkout := t.TempDir()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := Config{Projects: map[string]ProjectConfig{
		"registered": {Path: checkout, Store: "central"},
		"pathless":   {Store: "central"},
		"unmarked":   {Path: checkout},
		"gone":       {Path: filepath.Join(checkout, "missing"), Store: "central"},
		"notadir":    {Path: file, Store: "central"},
	}}
	cases := []struct {
		namespace, want, wantErr string
	}{
		{"registered", checkout, ""},
		{RootNamespace, "", "Root has no repository"},
		{"pathless", "", "project \"pathless\" has no local path in ~/.ticket/config.yaml"},
		{"unmarked", "", `project "unmarked" has no checkout registered on this machine`},
		{"unknown", "", `project "unknown" has no checkout registered on this machine`},
		{"gone", "", `project "gone" checkout ` + filepath.Join(checkout, "missing") + " is not a directory on this machine"},
		{"notadir", "", `project "notadir" checkout ` + file + " is not a directory on this machine"},
	}
	for _, tc := range cases {
		t.Run(tc.namespace, func(t *testing.T) {
			got, err := ExecutionDir(cfg, tc.namespace)
			if tc.wantErr == "" {
				if err != nil || got != tc.want {
					t.Fatalf("ExecutionDir = %q, %v; want %q", got, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ExecutionDir = %q, %v; want an error containing %q", got, err, tc.wantErr)
			}
			if got != "" {
				t.Errorf("a refusal returned a directory %q", got)
			}
		})
	}
}

// A run under TK_STORE_ROOT reads its local config from the override root, so
// the refusal names that file rather than the home one it never read.
func TestExecutionDirNamesTheOverrideRootsLocalConfig(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	root := t.TempDir()
	t.Setenv(StoreRootEnv, root)
	cfg := Config{Projects: map[string]ProjectConfig{"pathless": {Store: "central"}}}
	_, err := ExecutionDir(cfg, "pathless")
	want := `project "pathless" has no local path in ` + filepath.Join(root, ".ticket", "config.yaml")
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("ExecutionDir = %v; want an error containing %q", err, want)
	}
}

// gitRepo initializes a repository at dir with one commit, so `git worktree
// add` has a HEAD to branch from.
func gitRepo(t *testing.T, dir string) {
	t.Helper()
	for _, argv := range [][]string{
		{"init", "-q"},
		{"-c", "user.email=tk@test", "-c", "user.name=tk", "commit", "-q", "--allow-empty", "-m", "init"},
	} {
		if out, err := exec.Command("git", append([]string{"-C", dir}, argv...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v (%s)", argv, err, out)
		}
	}
}

func TestValidateExecutionDir(t *testing.T) {
	// t.TempDir is under a symlinked path on macOS, so every accepted answer is
	// compared canonical: the point of the check is where a path lands.
	canon := func(p string) string {
		eval, err := filepath.EvalSymlinks(p)
		if err != nil {
			t.Fatal(err)
		}
		return eval
	}
	base := t.TempDir()
	checkout := filepath.Join(base, "main")
	worktree := filepath.Join(base, "wt")
	unrelated := filepath.Join(base, "other")
	plain := filepath.Join(base, "plain")
	for _, d := range []string{checkout, unrelated, plain, filepath.Join(checkout, "sub")} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitRepo(t, checkout)
	gitRepo(t, unrelated)
	if out, err := exec.Command("git", "-C", checkout, "worktree", "add", "-q", worktree).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v (%s)", err, out)
	}
	// A nested repository inside the checkout has its own common dir.
	nested := filepath.Join(checkout, "nested")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	gitRepo(t, nested)
	// Aliases: one inside the checkout pointing at the worktree, one pointing
	// out of the repository entirely.
	toWorktree := filepath.Join(checkout, "link-wt")
	toUnrelated := filepath.Join(checkout, "link-other")
	if err := os.Symlink(worktree, toWorktree); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(unrelated, toUnrelated); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name, requested, want, wantErr string
	}{
		{"configured checkout", checkout, canon(checkout), ""},
		{"linked worktree", worktree, canon(worktree), ""},
		{"symlink to the worktree", toWorktree, canon(worktree), ""},
		{"unclean spelling", worktree + string(os.PathSeparator) + ".", canon(worktree), ""},
		{"subdirectory", filepath.Join(checkout, "sub"), "", "not a worktree root"},
		{"unrelated repository", unrelated, "", "belongs to another repository"},
		{"nested repository", nested, "", "belongs to another repository"},
		{"symlink out of the repository", toUnrelated, "", "belongs to another repository"},
		{"not a git worktree", plain, "", "not a git worktree"},
		{"missing", filepath.Join(base, "missing"), "", "not an existing directory"},
		{"a file", file, "", "not an existing directory"},
		{"empty", "", "", "dir is empty"},
		{"blank", "  ", "", "dir is empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateExecutionDir(checkout, nil, tc.requested)
			if tc.wantErr == "" {
				if err != nil || got != tc.want {
					t.Fatalf("ValidateExecutionDir = %q, %v; want %q", got, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("ValidateExecutionDir = %q, %v; want an error containing %q", got, err, tc.wantErr)
			}
			if got != "" {
				t.Errorf("a refusal returned a directory %q", got)
			}
		})
	}
}

func TestValidateExecutionDirWithoutGitCheckout(t *testing.T) {
	// A configured checkout that is not a repository still accepts itself; it
	// has no worktrees, so any other directory is refused.
	checkout := t.TempDir()
	other := t.TempDir()
	gitRepo(t, other)
	if got, err := ValidateExecutionDir(checkout, nil, checkout); err != nil || got != canonicalPath(checkout) {
		t.Fatalf("ValidateExecutionDir(self) = %q, %v", got, err)
	}
	if got, err := ValidateExecutionDir(checkout, nil, other); err == nil || !strings.Contains(err.Error(), "configured checkout") {
		t.Fatalf("ValidateExecutionDir(other) = %q, %v; want a refusal naming the configured checkout", got, err)
	}
}

func TestValidateExecutionDirFurtherCheckouts(t *testing.T) {
	base := canonicalPath(t.TempDir())
	configured := filepath.Join(base, "main")
	further := filepath.Join(base, "clone")
	worktree := filepath.Join(base, "clone-wt")
	enclosing := filepath.Join(base, "enclosing")
	inside := filepath.Join(enclosing, "inside")
	missing := filepath.Join(base, "missing")
	for _, d := range []string{configured, further, inside} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	gitRepo(t, further)
	gitRepo(t, enclosing)
	if out, err := exec.Command("git", "-C", further, "worktree", "add", "-q", worktree).CombinedOutput(); err != nil {
		t.Fatalf("git worktree add: %v (%s)", err, out)
	}

	// Neither a missing or non-repository entry before it nor a configured
	// checkout that is no repository stops a further checkout from matching.
	for _, dir := range []string{further, worktree} {
		if got, err := ValidateExecutionDir(configured, []string{missing, inside, further}, dir); err != nil || got != dir {
			t.Errorf("ValidateExecutionDir(%s) = %q, %v; want it accepted", dir, got, err)
		}
	}

	// An entry that is a plain directory inside a repository does not stand for
	// that repository.
	if got, err := ValidateExecutionDir(configured, []string{inside}, enclosing); err == nil {
		t.Errorf("the repository enclosing an entry was accepted as %q", got)
	}

	// Empty and relative entries resolve against the working directory, which
	// the config never named.
	t.Chdir(further)
	for _, entry := range []string{"", ".", "../clone"} {
		for _, dir := range []string{further, worktree} {
			if got, err := ValidateExecutionDir(configured, []string{entry}, dir); err == nil {
				t.Errorf("entry %q accepted %q", entry, got)
			}
		}
	}
}
