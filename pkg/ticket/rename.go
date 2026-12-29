package ticket

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/EnderRealm/ticket/v8/internal/project"
	"gopkg.in/yaml.v3"
)

// ProjectRename is what RenameProject changed, filled in as each part lands,
// so a rename that fails part-way still names everything it wrote.
type ProjectRename struct {
	Old string `json:"old"`
	New string `json:"new"`
	// PickedUp is a rename another machine made, which the shared store
	// already carries: only this machine's local config entry moved, and the
	// directory's spelling on disk when a pull left the old one.
	PickedUp bool `json:"picked_up"`
	// Rewritten is every ticket whose references to the old namespace were
	// rewritten, by its qualified ID after the rename.
	Rewritten []RenamedRefs `json:"rewritten"`
	// Directory is the store directory move, "" when there was none to move.
	Directory string `json:"directory,omitempty"`
	// Catalog reports that the catalog's entry for the namespace was renamed.
	Catalog bool `json:"catalog"`
	// Config is the config files written.
	Config []string `json:"config"`
	// Git is the commit that recorded a case-only directory move, "" for none.
	Git string `json:"git,omitempty"`
}

// RenamedRefs is one ticket a rename rewrote and the fields it rewrote.
type RenamedRefs struct {
	ID     string   `json:"id"`
	Fields []string `json:"fields"`
}

// RenameProject renames the registered project from to to in the central store
// at centralRoot: every qualified reference to from in any ticket's deps, links,
// parent, dep-cargo keys and implementation field, the store directory, the
// catalog entry and the project's key in the shared and local config. Bare IDs
// are not touched — inside the project they stay local, and outside it they
// never named it — and neither is prose: a description or a note saying
// NextBoard/x is history, not a reference.
//
// It is one write under the exclusive store lock, so no reader or writer on
// this machine sees half of it, and it refuses before writing anything when
// to breaks project.NameRule, is registered, has a config entry, has a store
// directory or a catalog entry (in any spelling but from's own, which is what
// lets a case-only rename through), or would differ only in case from another
// registered project; when from is not registered; and when the store cannot be
// read whole, since an unreadable file may hold a reference.
//
// The one state in which a registered to is not refused is a rename made on
// another machine: the shared config registers to and not from, to has a
// store directory, from has none (or is to's own directory under its old
// spelling), the catalog has no from, and this machine's local config still
// keys its entry by from. Then only that local entry moves to to, with the
// directory's on-disk spelling corrected, and PickedUp is set.
//
// centralRoot is the configured central root, project.CentralStoreRoot: the
// config is read and saved through project.Load and project.Save, which
// resolve it themselves.
//
// The parts land in this order: tickets, directory, catalog, config, and for a
// case-only rename in a git store, the commit recording the directory move. A
// failure while rewriting tickets leaves the store a re-run completes, since a
// rewritten reference no longer names from; a failure after the directory move
// is named, with everything res records as written, for finishing by hand.
func RenameProject(centralRoot, from, to string) (*ProjectRename, error) {
	res := &ProjectRename{Old: from, New: to, Rewritten: []RenamedRefs{}, Config: []string{}}
	if !project.RegistrableName(to) {
		return res, fmt.Errorf("cannot rename %q to %q: %s", from, to, project.NameRule)
	}
	if from == to {
		return res, fmt.Errorf("cannot rename %q to itself", from)
	}
	c := &central{root: centralRoot, ticketsDir: filepath.Join(centralRoot, ticketsDirName)}
	err := c.write(to, func(o *op) error {
		cfg, err := project.Load()
		if err != nil {
			return fmt.Errorf("load ticket config: %w", err)
		}
		if err := regularCatalog(c.root); err != nil {
			return err
		}
		cat, err := LoadCatalog(c.root)
		if err != nil {
			return err
		}
		entries, err := os.ReadDir(c.ticketsDir)
		if err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("listing namespaces in %s: %w", c.ticketsDir, err)
		}
		dirs := map[string]bool{}
		for _, e := range entries {
			if e.IsDir() {
				dirs[e.Name()] = true
			}
		}

		local, hasLocal := cfg.Projects[from]
		if hasLocal && !project.CentralRegistered(cfg, from) && project.CentralRegistered(cfg, to) {
			return o.pickUpRename(res, cfg, local, cat, dirs)
		}
		if err := o.checkRename(from, to, cfg, cat, dirs); err != nil {
			return err
		}
		return o.applyRename(res, cfg, cat, dirs[from])
	})
	return res, err
}

// checkRename is every refusal of a rename made here, against the state read
// under the lock. It writes nothing.
func (o *op) checkRename(from, to string, cfg project.Config, cat *Catalog, dirs map[string]bool) error {
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("cannot rename %q to %q: %s — nothing was changed", from, to, fmt.Sprintf(format, args...))
	}
	if !project.CentralRegistered(cfg, from) {
		return refuse("%q is not a registered project", from)
	}
	if project.CentralRegistered(cfg, to) {
		return refuse("%q is already registered", to)
	}
	if p, ok := cfg.Projects[to]; ok {
		return refuse("this machine's config already has an entry for %q (path %q)", to, p.Path)
	}
	after := project.Config{Projects: map[string]project.ProjectConfig{}}
	for name, p := range cfg.Projects {
		if name != from {
			after.Projects[name] = p
		}
	}
	after.Projects[to] = cfg.Projects[from]
	if twin := project.RegisteredCaseTwin(after, to); twin != "" {
		return refuse("%q differs only in case from the registered project %q, so the two would share one store directory", to, twin)
	}
	for name := range dirs {
		if name != from && strings.EqualFold(name, to) {
			return refuse("%s already has a store directory %q", o.c.ticketsDir, name)
		}
	}
	if cat != nil {
		for name := range cat.Namespaces {
			if name != from && strings.EqualFold(name, to) {
				return refuse("catalog %s already has the namespace %q", CatalogPath(o.c.root), name)
			}
		}
	}
	if _, err := lstatProjectDir(o.c.ticketsDir, from); err != nil {
		return refuse("%v", err)
	}
	if !o.snap.Complete {
		return o.incompleteError(fmt.Sprintf("renaming project %s", from))
	}
	return nil
}

// applyRename writes a rename checkRename passed, in the order RenameProject
// gives, recording each part in res as it lands.
func (o *op) applyRename(res *ProjectRename, cfg project.Config, cat *Catalog, hasDir bool) error {
	from, to := res.Old, res.New

	// The candidates come off the snapshot; each is re-read from its file
	// under its lock and written back as stored, so an epic's derived status
	// is not written over its stored one. The write skips op.validate on
	// purpose: the snapshot it judges by still names from, so every rewritten
	// reference would read as dangling, and a rename maps the graph onto
	// itself — every edge it rewrites lands on the same ticket it named.
	var ids []string
	for _, t := range o.snap.Tickets {
		if len(renameRefs(t, from, to)) > 0 {
			ids = append(ids, t.ID)
		}
	}
	sort.Strings(ids)
	for _, id := range ids {
		ns, bare := ParseNamespacedID(id)
		fields, err := o.rewriteRefs(ns, bare, from, to)
		if err != nil {
			return fmt.Errorf("rewriting the references in %s: %w", id, err)
		}
		if ns == from {
			ns = to
		}
		res.Rewritten = append(res.Rewritten, RenamedRefs{ID: FormatNamespacedID(ns, bare), Fields: fields})
	}

	if hasDir {
		if err := os.Rename(filepath.Join(o.c.ticketsDir, from), filepath.Join(o.c.ticketsDir, to)); err != nil {
			return fmt.Errorf("renaming the store directory: %w", err)
		}
		res.Directory = fmt.Sprintf("%s/%s -> %s/%s", ticketsDirName, from, ticketsDirName, to)
	}

	if _, ok := cat.entry(from); ok {
		if err := renameCatalogNamespace(o.c.root, from, to); err != nil {
			return err
		}
		res.Catalog = true
	}

	cfg.Projects[to] = cfg.Projects[from]
	delete(cfg.Projects, from)
	if err := project.Save(cfg); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	res.Config = configFilesWritten()

	if hasDir && strings.EqualFold(from, to) {
		commit, err := recordCaseOnlyMove(o.c.root, from, to)
		if err != nil {
			return err
		}
		res.Git = commit
	}
	return nil
}

// rewriteRefs rewrites one ticket's references to from under its lock, off
// its file as stored, and returns the fields it changed.
func (o *op) rewriteRefs(ns, bare, from, to string) ([]string, error) {
	s, err := o.store(ns)
	if err != nil {
		return nil, err
	}
	release, err := s.lockTicket(bare)
	if err != nil {
		return nil, err
	}
	defer release()
	path, err := s.ticketFile(bare)
	if err != nil {
		return nil, err
	}
	t, err := s.readFile(path)
	if err != nil {
		return nil, err
	}
	// updateLocked writes <id>.md, so a file holding another ID than its name
	// would be written to a second file rather than rewritten.
	if t.ID != bare {
		return nil, fmt.Errorf("%s is stored as %s: rename the file to %s.md first", filepath.Base(path), t.ID, t.ID)
	}
	fields := renameRefs(t, from, to)
	if len(fields) == 0 {
		return nil, nil
	}
	if err := s.updateLocked(t); err != nil {
		return nil, err
	}
	return fields, nil
}

// renameRefs rewrites, in t, every reference qualified with namespace from to
// the same ID in to, and returns the fields it changed. Matched exactly: a
// reference spelled in another case names another namespace.
func renameRefs(t *Ticket, from, to string) []string {
	swap := func(ref string) (string, bool) {
		if ns, bare := ParseNamespacedID(ref); ns == from {
			return FormatNamespacedID(to, bare), true
		}
		return ref, false
	}
	swapAll := func(refs []string) bool {
		changed := false
		for i, ref := range refs {
			if r, ok := swap(ref); ok {
				refs[i], changed = r, true
			}
		}
		return changed
	}
	var fields []string
	if swapAll(t.Deps) {
		fields = append(fields, "deps")
	}
	if swapAll(t.Links) {
		fields = append(fields, "links")
	}
	if r, ok := swap(t.Parent); ok {
		t.Parent = r
		fields = append(fields, "parent")
	}
	rekeyed := map[string]string{}
	for k, v := range t.DepCargo {
		if r, ok := swap(k); ok {
			delete(t.DepCargo, k)
			rekeyed[r] = v
		}
	}
	if len(rekeyed) > 0 {
		for k, v := range rekeyed {
			t.DepCargo[k] = v
		}
		fields = append(fields, "dep-cargo")
	}
	if t.Extra[ImplementationField] == from {
		t.Extra[ImplementationField] = to
		fields = append(fields, ImplementationField)
	}
	return fields
}

// pickUpRename moves this machine's local config entry from from to to once
// the shared store carries a rename made elsewhere, and corrects the store
// directory's spelling when a pull left the old one on a filesystem that folds
// case. Anything short of the whole rename having landed is refused.
func (o *op) pickUpRename(res *ProjectRename, cfg project.Config, local project.ProjectConfig, cat *Catalog, dirs map[string]bool) error {
	from, to := res.Old, res.New
	refuse := func(format string, args ...any) error {
		return fmt.Errorf("cannot pick up the rename of %q to %q: %s — nothing was changed", from, to, fmt.Sprintf(format, args...))
	}
	if p := cfg.Projects[to]; p.Path != "" || p.VerifyTimeout != "" || len(p.VerifyCheckouts) > 0 {
		return refuse("this machine's config already has an entry for %q (path %q)", to, p.Path)
	}
	if _, ok := cat.entry(from); ok {
		return refuse("catalog %s still has the namespace %q", CatalogPath(o.c.root), from)
	}
	respell := false
	switch {
	case dirs[to] && dirs[from]:
		return refuse("%s holds both %q and %q", o.c.ticketsDir, from, to)
	case dirs[to]:
	case dirs[from] && strings.EqualFold(from, to):
		respell = true
	default:
		return refuse("%s has no %q directory: run `tk sync` to pull the rename, then run this again", o.c.ticketsDir, to)
	}

	res.PickedUp = true
	if respell {
		if err := os.Rename(filepath.Join(o.c.ticketsDir, from), filepath.Join(o.c.ticketsDir, to)); err != nil {
			return fmt.Errorf("respelling the store directory: %w", err)
		}
		res.Directory = fmt.Sprintf("%s/%s -> %s/%s", ticketsDirName, from, ticketsDirName, to)
	}
	p := cfg.Projects[to]
	p.Path, p.VerifyTimeout, p.VerifyCheckouts = local.Path, local.VerifyTimeout, local.VerifyCheckouts
	cfg.Projects[to] = p
	delete(cfg.Projects, from)
	if err := project.Save(cfg); err != nil {
		return fmt.Errorf("saving config: %w", err)
	}
	res.Config = configFilesWritten()
	return nil
}

// configFilesWritten names the files project.Save writes, for the report.
func configFilesWritten() []string {
	var files []string
	if path, err := project.SharedConfigPath(); err == nil {
		files = append(files, path)
	}
	if path, err := project.ConfigPath(); err == nil {
		files = append(files, path)
	}
	return files
}

// renameCatalogNamespace renames the catalog's key for from to to, keeping its
// kind. The file is edited as a node tree, as activation edits it, so the
// order, styles and comments around the entry survive.
func renameCatalogNamespace(centralRoot, from, to string) error {
	path := CatalogPath(centralRoot)
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading catalog %s: %w", path, err)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return fmt.Errorf("parsing catalog %s: %w", path, err)
	}
	if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
		return fmt.Errorf("catalog %s is not a mapping", path)
	}
	top := doc.Content[0]
	renamed := false
	for i := 0; i+1 < len(top.Content); i += 2 {
		if top.Content[i].Value != "namespaces" || top.Content[i+1].Kind != yaml.MappingNode {
			continue
		}
		namespaces := top.Content[i+1]
		for j := 0; j+1 < len(namespaces.Content); j += 2 {
			if namespaces.Content[j].Value == from {
				namespaces.Content[j].Value = to
				renamed = true
			}
		}
	}
	if !renamed {
		return fmt.Errorf("catalog %s has no namespace %q to rename", path, from)
	}
	return replaceCatalog(centralRoot, &doc, "the rename", func(written *Catalog) error {
		if _, ok := written.entry(from); ok {
			return fmt.Errorf("the rename would write a catalog still holding %s", from)
		}
		if _, ok := written.entry(to); !ok {
			return fmt.Errorf("the rename would write a catalog without %s", to)
		}
		return nil
	})
}

// recordCaseOnlyMove commits a case-only move of the store directory when the
// central root is a git work tree that tracks the old directory, and returns
// the commit's short hash, or "" when there is nothing to record.
//
// `tk sync` cannot carry this move. With core.ignorecase, which git sets on a
// case-insensitive filesystem, `git add` matches tickets/nextboard/x.md to the
// tracked tickets/NextBoard/x.md and stages nothing; and sync's commit is a
// pathspec commit, which rebuilds the tree from HEAD and the working tree, and
// re-reads the old paths through the folding filesystem, so even an index
// holding the new spelling commits nothing. So the move is committed here from
// a temporary index — HEAD without the old directory, plus the new one as it
// stands — and the real index is pointed at that commit's entries. Everything
// else the rename wrote is left for `tk sync` to commit and push with it.
//
// Under TK_STORE_ROOT nothing is committed, on the terms `tk sync` refuses.
func recordCaseOnlyMove(root, from, to string) (string, error) {
	if _, isolated, _ := project.StoreRootOverride(); isolated {
		return "", nil
	}
	oldPath := ticketsDirName + "/" + from
	newPath := ticketsDirName + "/" + to
	if out, err := runGit(root, nil, "rev-parse", "--is-inside-work-tree"); err != nil || out != "true" {
		return "", nil
	}
	if out, err := runGit(root, nil, "ls-tree", "-r", "--name-only", "HEAD", "--", oldPath); err != nil || out == "" {
		return "", nil
	}
	fail := func(err error) error {
		return fmt.Errorf("the rename is written, but git could not record the case-only move of %s to %s, which `tk sync` cannot stage: %w. Record it by hand in %s with `git rm -r --cached -- %s`, `git add -- %s` and a commit of the index, then run `tk sync`",
			oldPath, newPath, err, root, oldPath, newPath)
	}
	tmp, err := os.MkdirTemp("", "tk-rename-")
	if err != nil {
		return "", fail(err)
	}
	defer os.RemoveAll(tmp)
	index := []string{"GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}
	for _, args := range [][]string{
		{"read-tree", "HEAD"},
		{"rm", "-r", "--cached", "--quiet", "--", oldPath},
		{"add", "--", newPath},
		{"commit", "--quiet", "-m", fmt.Sprintf("tk: rename project %s to %s", from, to)},
	} {
		if _, err := runGit(root, index, args...); err != nil {
			return "", fail(err)
		}
	}
	for _, args := range [][]string{
		{"rm", "-r", "--cached", "--quiet", "--force", "--ignore-unmatch", "--", oldPath},
		{"reset", "--quiet", "--", newPath},
	} {
		if _, err := runGit(root, nil, args...); err != nil {
			return "", fail(err)
		}
	}
	commit, err := runGit(root, nil, "rev-parse", "--short", "HEAD")
	if err != nil {
		return "", fail(err)
	}
	return commit, nil
}

// runGit runs git in dir with env added, returning its trimmed output, and an
// error carrying that output when it fails.
func runGit(dir string, env []string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	text := strings.TrimSpace(string(out))
	if err != nil {
		return "", fmt.Errorf("git %s: %v (%s)", strings.Join(args, " "), err, SanitizeControl(text))
	}
	return text, nil
}
