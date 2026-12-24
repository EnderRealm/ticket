package ticket

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
)

// GraphFileKey is the key under which each row of a tk server's GET
// /api/graph?full=true carries the ticket's file, as Serialize writes the
// ticket the snapshot holds. SnapshotFromGraph parses it back.
const GraphFileKey = "ticket_file"

// graphBody is the part of a GET /api/graph?full=true body SnapshotFromGraph
// reads. CrossProjectParents is a pointer so a server that does not serve it
// is told apart from one serving false. Precondition is ticket_show's key,
// which every full row carries.
type graphBody struct {
	Snapshot            string     `json:"snapshot"`
	Complete            bool       `json:"complete"`
	Namespaces          []string   `json:"namespaces"`
	CrossProjectParents *bool      `json:"cross_project_parents"`
	Skips               []FileSkip `json:"skips"`
	Tickets             []graphRow `json:"tickets"`
}

type graphRow struct {
	ID           string `json:"id"`
	File         string `json:"ticket_file"`
	Precondition string `json:"precondition"`
}

// SnapshotFromGraph rebuilds the Snapshot a tk server answered GET
// /api/graph?full=true from, out of that response's body, for a client that
// holds no store. Each ticket is parsed from its row's file and carries the
// row's precondition; the graph — each leaf placed under its epic or stamped
// with why not, each epic derived — is built by the rules the server's own
// snapshot was, under the cross-project setting and the skips the response
// serves. The result answers Get, Tickets, Children, IsBlocked, Frontier,
// Diagnostics and Revision as the server's snapshot does, and is refused
// rather than returned when its revision or completeness is not the one served.
func SnapshotFromGraph(r io.Reader) (*Snapshot, error) {
	var g graphBody
	if err := json.NewDecoder(r).Decode(&g); err != nil {
		return nil, fmt.Errorf("decode the graph: %w", err)
	}
	if g.CrossProjectParents == nil {
		return nil, errors.New("the graph does not say whether cross-project parents are activated: the server does not serve a graph a snapshot can be rebuilt from")
	}

	// The server's snapshot concatenated each namespace's skips and tickets
	// in the order it read the namespaces, so the sources are rebuilt in an
	// order consistent with both: a namespace read in full joins, in the order
	// namespaces lists them, no later than its first skip or ticket, and one
	// that could not be read joins at its skip.
	var sources []namespaceSource
	index := map[string]int{}
	next := 0
	reach := func(ns string) bool {
		for {
			if _, ok := index[ns]; ok {
				return true
			}
			if next == len(g.Namespaces) {
				return false
			}
			index[g.Namespaces[next]] = len(sources)
			sources = append(sources, namespaceSource{name: g.Namespaces[next]})
			next++
		}
	}
	for _, skip := range g.Skips {
		if skip.Kind == FileSkipNamespace {
			index[skip.Project] = len(sources)
			sources = append(sources, namespaceSource{name: skip.Project, err: skip.Error})
			continue
		}
		if !reach(skip.Project) {
			return nil, fmt.Errorf("skip %s names namespace %q, which the graph does not list", skipLine(skip), skip.Project)
		}
		src := &sources[index[skip.Project]]
		src.skips = append(src.skips, skip)
	}
	for i, row := range g.Tickets {
		if row.File == "" {
			return nil, fmt.Errorf("row %d (%s) carries no %s: rebuild from GET /api/graph?full=true", i, row.ID, GraphFileKey)
		}
		t, err := Parse(strings.NewReader(row.File))
		if err != nil {
			return nil, fmt.Errorf("row %d (%s): %w", i, row.ID, err)
		}
		ns, bare := ParseNamespacedID(t.ID)
		if !reach(ns) {
			return nil, fmt.Errorf("row %d (%s) is in namespace %q, which the graph does not list", i, t.ID, ns)
		}
		t.ID, t.version, t.namespace = bare, row.Precondition, ns
		src := &sources[index[ns]]
		src.tickets = append(src.tickets, t)
	}
	for next < len(g.Namespaces) {
		reach(g.Namespaces[next])
	}

	snap := buildSnapshot(sources, *g.CrossProjectParents)
	if rev := snap.Revision(); rev != g.Snapshot || snap.Complete != g.Complete {
		return nil, fmt.Errorf("the rebuilt graph (snapshot %s, complete %t) is not the one served (snapshot %s, complete %t)", rev, snap.Complete, g.Snapshot, g.Complete)
	}
	return snap, nil
}
