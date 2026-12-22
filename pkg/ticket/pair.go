package ticket

import (
	"fmt"
	"maps"
	"path/filepath"
	"sort"
	"strings"
)

// MutatePair is Mutate over two tickets that change together, such as the two
// sides of a link. Both are read under their locks and handed to fn, both are
// judged, and both are staged before either file is replaced, all in one hold
// of the exclusive store lock, so a refusal or a write the store cannot make
// leaves both files as they were and no reader sees one side without the
// other. Should the second rename fail after the first landed, the first is
// restored. The two may live in different namespaces of a central store.
//
// fn is bound as Mutate's is, for both tickets. The tickets come back in the
// order they were named. It is for the stores this package owns; any other is
// refused.
func MutatePair(store Store, idA, idB string, fn func(a, b *Ticket) error) (*Ticket, *Ticket, error) {
	switch st := store.(type) {
	case *FileStore:
		return mutatePair(st, idA, st, idB, false, fn)
	case *MultiStore:
		sides := make([]*FileStore, 2)
		ids := []string{idA, idB}
		for i, id := range ids {
			proj, bare := ParseNamespacedID(id)
			if proj == "" {
				matched, err := st.resolveAcrossProjects(bare, (*FileStore).getStored)
				if err != nil {
					return nil, nil, err
				}
				proj, bare = ParseNamespacedID(matched.ID)
			}
			s, err := st.storeFor(proj)
			if err != nil {
				return nil, nil, err
			}
			sides[i], ids[i] = s, bare
		}
		return mutatePair(sides[0], ids[0], sides[1], ids[1], true, fn)
	}
	return nil, nil, fmt.Errorf("a store of type %T cannot write two tickets in one operation", store)
}

// pairSide is one ticket of a MutatePair in progress.
type pairSide struct {
	s     *FileStore
	id    string // bare, as the file is named
	key   string // qualified, as the snapshot and the lock order know it
	t     *Ticket
	prior Ticket
}

// mutatePair is MutatePair over the project stores the two tickets live in.
// qualified hands fn and the caller namespaced IDs, as a MultiStore does.
func mutatePair(sA *FileStore, idA string, sB *FileStore, idB string, qualified bool, fn func(a, b *Ticket) error) (*Ticket, *Ticket, error) {
	for _, s := range []*FileStore{sA, sB} {
		if err := s.guardWrite(); err != nil {
			return nil, nil, fmt.Errorf("update: %w", err)
		}
	}
	sides := []*pairSide{{s: sA, id: idA}, {s: sB, id: idB}}
	err := centralFor(sA).write(sA.Project, func(o *op) error {
		if err := o.c.guard(sB.Project); err != nil {
			return err
		}
		for _, sd := range sides {
			path, err := sd.s.Resolve(sd.id)
			if err != nil {
				return err
			}
			sd.id = strings.TrimSuffix(filepath.Base(path), ".md")
			sd.key = FormatNamespacedID(sd.s.Project, sd.id)
		}
		if sides[0].key == sides[1].key {
			return fmt.Errorf("%s is named twice: a pair write changes two tickets", sides[0].key)
		}
		// Taken in sorted qualified-ID order, the order every multi-ticket
		// write takes its ticket locks in.
		ordered := []*pairSide{sides[0], sides[1]}
		sort.Slice(ordered, func(i, j int) bool { return ordered[i].key < ordered[j].key })
		for _, sd := range ordered {
			release, err := sd.s.lockTicket(sd.id)
			if err != nil {
				return err
			}
			defer release()
		}
		for _, sd := range sides {
			t, err := sd.s.getStored(sd.id)
			if err != nil {
				return err
			}
			o.stamp(sd.key, t)
			sd.prior = *t
			sd.prior.Deps = copyStrings(t.Deps)
			sd.prior.Links = copyStrings(t.Links)
			sd.prior.DepCargo = maps.Clone(t.DepCargo)
			if qualified {
				t.ID = sd.key
			}
			sd.t = t
		}
		if err := fn(sides[0].t, sides[1].t); err != nil {
			return err
		}
		for _, sd := range sides {
			want := sd.id
			if qualified {
				want = sd.key
			}
			if sd.t.ID != want {
				return fmt.Errorf("%s reads as %s: a mutation writes the file it was read from, and these do not agree", want, sd.t.ID)
			}
			sd.t.ID = sd.id
			if err := o.validate(sd.s.Project, &sd.prior, sd.t); err != nil {
				return fmt.Errorf("update: %w", err)
			}
		}
		wa, err := sA.stageUpdate(sides[0].t)
		if err != nil {
			return err
		}
		wb, err := sB.stageUpdate(sides[1].t)
		if err != nil {
			wa.discard()
			return err
		}
		if err := wa.publish(); err != nil {
			wb.discard()
			return err
		}
		if err := wb.publish(); err != nil {
			if rerr := wa.restore(); rerr != nil {
				return fmt.Errorf("%w; %s was written and could not be restored, so it holds this change alone: %v", err, sides[0].key, rerr)
			}
			return err
		}
		wa.log()
		wb.log()
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	if qualified {
		for _, sd := range sides {
			sd.t.ID = sd.key
		}
	}
	return sides[0].t, sides[1].t, nil
}
