package ticket

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/EnderRealm/ticket/v8/internal/project"
)

// TestActivateEditsEveryCatalogShape: activation starts from no catalog, from
// one whose namespaces key holds nothing, and from one a staged activation
// left in flow style, and in each it adds only what is missing, keeps what is
// there as written, and produces a catalog every reader accepts.
func TestActivateEditsEveryCatalogShape(t *testing.T) {
	for _, tc := range []struct {
		name, catalog string
		keep          []string
	}{
		{name: "no catalog"},
		{name: "empty namespaces", catalog: "# kept\nnamespaces:\n", keep: []string{"# kept"}},
		{
			name:    "staged flow style",
			catalog: "required_features: [root-namespace]\nnamespaces:\n  _root: {kind: root}\n  old: {kind: legacy} # retired\n",
			keep:    []string{"[root-namespace, cross-project-parents]", "_root: {kind: root}", "old: {kind: legacy} # retired"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := catalogRoot(t)
			if tc.catalog != "" {
				writeCatalog(t, root, tc.catalog)
			}
			for _, ns := range []string{"proj", "old", project.RootNamespace} {
				if ns == project.RootNamespace && !strings.Contains(tc.catalog, "_root") {
					continue
				}
				mkNamespaceDir(t, root, ns)
			}
			cfg := registered(root, "proj")

			act, err := Activate(root, cfg, nil, false)
			if err != nil {
				t.Fatalf("Activate: %v", err)
			}
			if !act.Changed() {
				t.Fatal("activation of an unactivated store wrote nothing")
			}
			cat, err := LoadCatalog(root)
			if err != nil {
				t.Fatalf("activated catalog does not load: %v", err)
			}
			if !cat.RootActivated() || !cat.CrossProjectParentsActivated() || len(cat.RequiredFeatures) != 2 {
				t.Errorf("required features = %v", cat.RequiredFeatures)
			}
			for ns, kind := range map[string]NamespaceKind{project.RootNamespace: KindRoot, "proj": KindProject, "old": KindLegacy} {
				if cat.Namespaces[ns].Kind != kind {
					t.Errorf("%s catalogued as %q, want %q", ns, cat.Namespaces[ns].Kind, kind)
				}
			}
			raw, _ := os.ReadFile(CatalogPath(root))
			for _, want := range tc.keep {
				if !strings.Contains(string(raw), want) {
					t.Errorf("catalog lost %q:\n%s", want, raw)
				}
			}
			inv, err := ReadInventory(root, cfg)
			if err != nil || !inv.Complete {
				t.Errorf("inventory after activation: complete = %v, err = %v, %q", inv.Complete, err, inv.Diagnostics)
			}

			again, err := Activate(root, cfg, nil, false)
			if err != nil || again.Changed() {
				t.Errorf("re-activation = %+v, %v; want nothing to write", again, err)
			}
		})
	}
}

// TestActivatedCatalogWriterRefusesALinkedCatalog: the writer checks the file
// itself, not only the plan before it, so a catalog swapped for a symlink is
// neither read through nor replaced.
func TestActivatedCatalogWriterRefusesALinkedCatalog(t *testing.T) {
	root := catalogRoot(t)
	target := filepath.Join(t.TempDir(), "secret.yaml")
	const secret = "namespaces: {}\ntoken: dummy-secret-token\n"
	if err := os.WriteFile(target, []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, CatalogPath(root)); err != nil {
		t.Fatal(err)
	}

	err := writeActivatedCatalog(root, []ActivatedNamespace{{Name: "proj", Kind: KindProject}}, []string{FeatureRootNamespace})
	if err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("writer over a linked catalog = %v, want refused", err)
	}
	if info, err := os.Lstat(CatalogPath(root)); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Errorf("the link must be left as found (err %v)", err)
	}
	if got, _ := os.ReadFile(target); string(got) != secret {
		t.Errorf("link target changed: %q", got)
	}
}

// TestActivateReRunCompletesAfterAFailedMarkerWrite: a marker write that fails
// once the catalog entries are written leaves a store the re-run completes,
// even with a registered namespace whose directory activation itself creates.
// The failing marker is old's, in a directory this uid cannot write; proj sorts
// after it, so its marker is never reached on the first run.
func TestActivateReRunCompletesAfterAFailedMarkerWrite(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes every directory")
	}
	root := catalogRoot(t)
	old := mkNamespaceDir(t, root, "old")
	cfg := registered(root, "proj")
	if err := os.Chmod(old, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(old, 0o755) })

	if _, err := Activate(root, cfg, nil, false); err == nil || !strings.Contains(err.Error(), `marker for "old"`) {
		t.Fatalf("first activation = %v, want the old marker write to fail", err)
	}
	if cat, err := LoadCatalog(root); err != nil || cat == nil || len(cat.RequiredFeatures) != 0 {
		t.Fatalf("after the failed marker write: catalog %+v, %v; want entries written and no feature required", cat, err)
	}

	if err := os.Chmod(old, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Activate(root, cfg, nil, false); err != nil {
		t.Fatalf("re-run: %v", err)
	}
	cat, err := LoadCatalog(root)
	if err != nil {
		t.Fatal(err)
	}
	if !cat.RootActivated() || !cat.CrossProjectParentsActivated() {
		t.Errorf("required features = %v", cat.RequiredFeatures)
	}
	for ns, kind := range map[string]NamespaceKind{project.RootNamespace: KindRoot, "proj": KindProject, "old": KindLegacy} {
		if cat.Namespaces[ns].Kind != kind {
			t.Errorf("%s catalogued as %q, want %q", ns, cat.Namespaces[ns].Kind, kind)
		}
		if !markerExists(filepath.Join(root, "tickets", ns)) {
			t.Errorf("%s has no %s marker", ns, NamespaceMarker)
		}
	}
	inv, err := ReadInventory(root, cfg)
	if err != nil || !inv.Complete {
		t.Errorf("inventory after re-run: complete = %v, err = %v, %q", inv.Complete, err, inv.Diagnostics)
	}
}

// TestActivateRefusesToDropWhatAMergeKeySupplies: a feature or namespace the
// catalog holds only through a YAML merge key would be overridden by the
// direct field activation writes, so activation refuses, applied or planned,
// first run or repeated, and leaves the store as it was: no catalog edit, no
// directory for fresh, no marker.
func TestActivateRefusesToDropWhatAMergeKeySupplies(t *testing.T) {
	for _, tc := range []struct {
		name, catalog string
		want          []string
	}{
		{
			name: "features and namespaces",
			catalog: "defaults: &defaults\n  required_features: [cross-project-parents]\n  namespaces:\n    old: {kind: legacy}\n    proj: {kind: project}\n" +
				"<<: *defaults\n",
			want: []string{"feature cross-project-parents", "namespace old (legacy)", "namespace proj (project)"},
		},
		{
			name: "features alone",
			catalog: "defaults: &defaults\n  required_features: [cross-project-parents]\n" +
				"<<: *defaults\nnamespaces:\n  old: {kind: legacy}\n  proj: {kind: project}\n",
			want: []string{"feature cross-project-parents"},
		},
		{
			name: "namespaces alone",
			catalog: "defaults: &defaults\n  namespaces:\n    old: {kind: legacy}\n    proj: {kind: project}\n" +
				"<<: *defaults\nrequired_features: [root-namespace, cross-project-parents]\n",
			want: []string{"namespace old (legacy)", "namespace proj (project)"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := catalogRoot(t)
			writeCatalog(t, root, tc.catalog)
			mkNamespaceDir(t, root, "old")
			mkNamespaceDir(t, root, "proj")
			cfg := registered(root, "proj", "fresh")
			before := snapshotTree(t, root)

			for _, dryRun := range []bool{false, false, true} {
				_, err := Activate(root, cfg, nil, dryRun)
				if err == nil {
					cat, loadErr := LoadCatalog(root)
					t.Fatalf("dry-run=%v: activated, leaving %+v (load err %v); want refused naming %q", dryRun, cat, loadErr, tc.want)
				}
				if !errors.Is(err, ErrActivationRefused) {
					t.Errorf("dry-run=%v: want ErrActivationRefused, got %v", dryRun, err)
				}
				for _, want := range tc.want {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("dry-run=%v: refusal should name %q, got: %v", dryRun, want, err)
					}
				}
				assertTreeUnchanged(t, before, snapshotTree(t, root))
				if raw, _ := os.ReadFile(CatalogPath(root)); string(raw) != tc.catalog {
					t.Errorf("dry-run=%v: refused activation rewrote the catalog:\n%s", dryRun, raw)
				}
			}
		})
	}
}

// TestActivateKeepsWhatAMergeKeySupplies: a merge key that activation's own
// fields do not override is no reason to refuse. What it supplies is still
// there afterwards, and a second activation changes nothing.
func TestActivateKeepsWhatAMergeKeySupplies(t *testing.T) {
	for _, tc := range []struct{ name, catalog string }{
		{
			name: "inherited features already complete",
			catalog: "defaults: &defaults\n  required_features: [root-namespace, cross-project-parents]\n" +
				"<<: *defaults\nnamespaces:\n  old: {kind: legacy}\n",
		},
		{
			name: "merge key inside namespaces",
			catalog: "retired: &retired\n  old: {kind: legacy}\n" +
				"required_features: [cross-project-parents]\nnamespaces:\n  <<: *retired\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := catalogRoot(t)
			writeCatalog(t, root, tc.catalog)
			mkNamespaceDir(t, root, "old")
			cfg := registered(root, "proj")

			if _, err := Activate(root, cfg, nil, false); err != nil {
				t.Fatalf("Activate: %v", err)
			}
			cat, err := LoadCatalog(root)
			if err != nil {
				t.Fatal(err)
			}
			if !cat.RootActivated() || !cat.CrossProjectParentsActivated() {
				t.Errorf("required features = %v", cat.RequiredFeatures)
			}
			for ns, kind := range map[string]NamespaceKind{project.RootNamespace: KindRoot, "proj": KindProject, "old": KindLegacy} {
				if cat.Namespaces[ns].Kind != kind {
					t.Errorf("%s catalogued as %q, want %q", ns, cat.Namespaces[ns].Kind, kind)
				}
			}

			activated, _ := os.ReadFile(CatalogPath(root))
			before := snapshotTree(t, root)
			again, err := Activate(root, cfg, nil, false)
			if err != nil || again.Changed() {
				t.Errorf("re-activation = %+v, %v; want nothing to write", again, err)
			}
			assertTreeUnchanged(t, before, snapshotTree(t, root))
			if raw, _ := os.ReadFile(CatalogPath(root)); string(raw) != string(activated) {
				t.Errorf("re-activation rewrote the catalog:\n%s", raw)
			}
		})
	}
}

// TestCatalogueRegisteredRefusesToDropInheritedNamespaces: registration goes
// through activation's catalog writer, so it is held to the same check.
func TestCatalogueRegisteredRefusesToDropInheritedNamespaces(t *testing.T) {
	const catalog = "defaults: &defaults\n  namespaces:\n    old: {kind: legacy}\n<<: *defaults\nrequired_features: [root-namespace]\n"
	root := catalogRoot(t)
	writeCatalog(t, root, catalog)
	before := snapshotTree(t, root)
	for range 2 {
		if err := CatalogueRegistered(root, "proj"); err == nil || !strings.Contains(err.Error(), "namespace old (legacy)") {
			t.Errorf("CatalogueRegistered = %v, want refused naming old", err)
		}
		assertTreeUnchanged(t, before, snapshotTree(t, root))
		if raw, _ := os.ReadFile(CatalogPath(root)); string(raw) != catalog {
			t.Errorf("refused registration rewrote the catalog:\n%s", raw)
		}
	}
}
