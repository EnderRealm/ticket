package server

import (
	"embed"
	"encoding/json"
	"net/http"

	ticketmcp "github.com/EnderRealm/ticket/v8/internal/mcp"
	"github.com/EnderRealm/ticket/v8/pkg/ticket"
)

// Only the static shell is public. All records, including the initial
// decision queue, come from the same authenticated API as other clients.
//
//go:embed web/*.html web/*.css web/*.js
var webAssets embed.FS

// webPolicy keeps text Weaver shows from running as script, which could take
// the tokens the browser saves. Views set inline style attributes.
const webPolicy = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; connect-src 'self'; " +
	"object-src 'none'; base-uri 'none'; frame-ancestors 'none'"

func registerWeb(mux *http.ServeMux) {
	assets := http.FileServerFS(webAssets)
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", webPolicy)
		http.ServeFileFS(w, r, webAssets, "web/index.html")
	})
	mux.HandleFunc("GET /web/{asset}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", webPolicy)
		assets.ServeHTTP(w, r)
	})
}

type dashboardJSON struct {
	LoomAvailable bool           `json:"loom_available,omitempty"`
	ShuttleOrigin string         `json:"shuttle_origin,omitempty"`
	Version       string         `json:"version"`
	Release       *Release       `json:"release,omitempty"`
	Snapshot      string         `json:"snapshot"`
	Complete      bool           `json:"complete"`
	Namespaces    []string       `json:"namespaces"`
	Diagnostics   []string       `json:"diagnostics,omitempty"`
	Tickets       []dashboardRow `json:"tickets"`
}

// Keep derived fields outside the summary. Ticket extra fields share the
// summary's top level and may have the same names.
type manualCheck struct {
	Criterion   string `json:"criterion"`
	Instruction string `json:"instruction"`
}

type dashboardRow struct {
	Ticket      json.Marshaler `json:"ticket"`
	Frontier    bool           `json:"frontier,omitempty"`
	Blocked     bool           `json:"blocked,omitempty"`
	Parent      string         `json:"parent,omitempty"`
	HasCriteria bool           `json:"has_criteria,omitempty"`
	Checks      []manualCheck  `json:"checks,omitempty"`
	TestCount   int            `json:"test_count,omitempty"`
	Revision    string         `json:"revision,omitempty"`
}

// The queue, project counts and their drill-downs must describe one
// reading, including blockers outside the projects selected in the browser.
func (a *api) dashboard(w http.ResponseWriter, r *http.Request) {
	snap, ok := a.snapshot(w)
	if !ok {
		return
	}
	out := dashboardJSON{
		ShuttleOrigin: a.shuttleOrigin,
		LoomAvailable: a.loomBin != "",
		Version:       a.version, Release: a.release, Snapshot: snap.Revision(), Complete: snap.Complete,
		Namespaces: nonNil(snap.Namespaces()), Diagnostics: snap.Diagnostics(),
		Tickets: make([]dashboardRow, 0, len(snap.Tickets)),
	}
	frontier := make(map[string]bool)
	for _, t := range snap.Frontier() {
		frontier[t.ID] = true
	}
	for _, t := range snap.Tickets {
		if _, ok := snap.Get(t.ID); !ok {
			// A duplicate qualified ID is reported in the diagnostics.
			continue
		}
		row := dashboardRow{Ticket: ticketmcp.Summary(t), Frontier: frontier[t.ID], Revision: t.Precondition()}
		if t.Status == ticket.StatusOpen || t.Status == ticket.StatusReady {
			row.Blocked = snap.IsBlocked(t.ID) || ticket.WaitingOn(t) != ""
		}
		if t.Parent != "" && ticket.RelationshipIssue(t) == "" {
			ns, _ := ticket.ParseNamespacedID(t.ID)
			row.Parent = ticket.QualifyRef(ns, t.Parent)
		}
		switch t.Status {
		case ticket.StatusBacklog, ticket.StatusReady, ticket.StatusTesting, ticket.StatusOpen:
			criteria := ticket.ParseCriteria(ticket.AcceptanceCriteria(t.Body))
			row.HasCriteria = len(criteria) > 0
			for _, criterion := range criteria {
				if criterion.Kind() == ticket.CriterionTest {
					row.TestCount++
					if t.Status == ticket.StatusTesting {
						row.Checks = append(row.Checks, manualCheck{Criterion: criterion.Text, Instruction: criterion.TestText})
					}
				}
			}
		}
		out.Tickets = append(out.Tickets, row)
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, out)
}
